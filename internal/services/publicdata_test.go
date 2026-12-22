package services_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"swarmmemo/internal/allowance"
	"swarmmemo/internal/services"
	"swarmmemo/internal/services/servicestest"
)

// pdKey is the api.data.gov and FRED key the fakes expect. No test may find
// it in a result, a record, the cache or an error.
const pdKey = "pdkey-SECRET-8e1b77aa90"

const fixtures = "testdata/public_data/"

// pdFake is one upstream host, served by its own httptest server.
type pdFake struct {
	host  string
	srv   *httptest.Server
	route func(r *http.Request) (file string, status int)

	mu       sync.Mutex
	hits     int
	mode     string // "", "500", "403", "redirect", "garbage"
	redirect string
	urls     []string
	headers  []http.Header
}

func (f *pdFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits++
	f.urls = append(f.urls, r.URL.String())
	f.headers = append(f.headers, r.Header.Clone())
	mode, redirect := f.mode, f.redirect
	f.mu.Unlock()
	switch mode {
	case "500":
		w.WriteHeader(500)
		return
	case "403":
		w.WriteHeader(403)
		return
	case "redirect":
		http.Redirect(w, r, redirect, http.StatusFound)
		return
	case "garbage":
		fmt.Fprint(w, "<html>not what you expected</html>")
		return
	}
	file, status := f.route(r)
	if status == 0 {
		status = 200
	}
	w.WriteHeader(status)
	if file != "" {
		body, err := os.ReadFile(fixtures + file)
		if err != nil {
			panic(err)
		}
		_, _ = w.Write(body)
	}
}

func (f *pdFake) set(mode string) {
	f.mu.Lock()
	f.mode = mode
	f.mu.Unlock()
}

func (f *pdFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits
}

func (f *pdFake) seen() ([]string, []http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.urls...), append([]http.Header{}, f.headers...)
}

// pdRoutes is each upstream's fixture routing, by path and query, as the
// real service answers.
func pdRoutes(v *pdEnv) map[string]func(r *http.Request) (string, int) {
	keyed := func(r *http.Request) bool {
		return r.Header.Get("X-Api-Key") == pdKey && r.URL.Query().Get("api_key") == ""
	}
	fredKeyed := func(r *http.Request) bool { return r.URL.Query().Get("api_key") == pdKey }
	return map[string]func(r *http.Request) (string, int){
		"www.ncei.noaa.gov": func(r *http.Request) (string, int) {
			if r.URL.Path != "/access/services/data/v1" {
				return "", 404
			}
			v.mu.Lock()
			defer v.mu.Unlock()
			return v.noaaFile, 200
		},
		"noaadata.apps.nsidc.org": func(r *http.Request) (string, int) {
			if r.URL.Path != "/NOAA/G02135/north/daily/data/N_seaice_extent_daily_v4.0.csv" {
				return "", 404
			}
			return "nsidc_extent.csv", 200
		},
		"www.fsis.usda.gov": func(r *http.Request) (string, int) { return "fsis_recalls.json", 200 },
		"api.fda.gov": func(r *http.Request) (string, int) {
			if strings.Contains(strings.ToLower(r.URL.Query().Get("search")), `recalling_firm:"capped`) {
				return "fda_enforcement_capped.json", 200
			}
			if strings.Contains(strings.ToLower(r.URL.Query().Get("search")), `recalling_firm:"reser`) {
				return "fda_enforcement.json", 200
			}
			if q := r.URL.Query(); q.Get("search") == "" && q.Get("limit") == "1" {
				return "fda_meta.json", 200 // the feed-wide row: meta.last_updated
			}
			return "fda_not_found.json", 404
		},
		"www.fda.gov": func(r *http.Request) (string, int) {
			if r.URL.Path != "/about-fda/contact-fda/stay-informed/rss-feeds/food-safety-recalls/rss.xml" {
				return "", 404
			}
			return "fda_announcements.xml", 200
		},
		"api.congress.gov": func(r *http.Request) (string, int) {
			if !keyed(r) {
				return "", 403
			}
			return "congress_bills.json", 200
		},
		"api.open.fec.gov": func(r *http.Request) (string, int) {
			if !keyed(r) {
				return "", 403
			}
			if strings.HasPrefix(r.URL.Path, "/v1/candidates/search/") {
				if strings.EqualFold(r.URL.Query().Get("q"), "Harris") {
					return "fec_search_harris.json", 200
				}
				return "fec_search.json", 200
			}
			if r.URL.Path == "/v1/candidate/H2TX30123/totals/" {
				return "fec_totals.json", 200
			}
			if r.URL.Path == "/v1/candidate/P00009423/totals/" {
				return "fec_totals_harris.json", 200
			}
			if r.URL.Path == "/v1/candidate/S8GA00180/totals/" {
				return "fec_totals_aggregate.json", 200
			}
			if r.URL.Path == "/v1/candidate/P80009848/totals/" || r.URL.Path == "/v1/candidate/H0XX00000/totals/" {
				return "fec_totals_empty.json", 200
			}
			return "", 404
		},
		"api.coingecko.com": func(r *http.Request) (string, int) { return "coingecko_price.json", 200 },
		"api.stlouisfed.org": func(r *http.Request) (string, int) {
			if !fredKeyed(r) {
				return "", 400
			}
			q := r.URL.Query()
			switch {
			case r.URL.Path == "/fred/releases":
				return "fred_releases.json", 200
			case r.URL.Path == "/fred/release/dates":
				return "fred_release_dates.json", 200
			case q.Get("series_id") == "GDPC1":
				return "fred_gdpc1.json", 200
			case q.Get("series_id") == "DFEDTARU":
				return "fred_dfedtaru.json", 200
			case q.Get("series_id") == "DFEDTARL":
				return "fred_dfedtarl.json", 200
			case q.Get("series_id") == "GDPNOW":
				return "fred_gdpnow_vintages.json", 200
			}
			return "", 400
		},
		"stats.bis.org": func(r *http.Request) (string, int) {
			area := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/data/WS_CBPOL/D."), "/all")
			v.mu.Lock()
			fail := v.bisFail[area]
			v.mu.Unlock()
			if fail {
				return "", 500
			}
			if _, err := os.Stat(fixtures + "bis_" + area + ".csv"); err == nil {
				return "bis_" + area + ".csv", 200
			}
			return "bis_default.csv", 200
		},
		"api.bcb.gov.br": func(r *http.Request) (string, int) {
			v.mu.Lock()
			defer v.mu.Unlock()
			if v.bcbFile != "" {
				return v.bcbFile, 200
			}
			return "bcb_selic.json", 200
		},
		"www.bankofcanada.ca": func(r *http.Request) (string, int) {
			if r.URL.Path != "/valet/observations/V39079/json" {
				return "", 404
			}
			v.mu.Lock()
			fail, file := v.bocFail, v.bocFile
			v.mu.Unlock()
			if fail {
				return "", 500
			}
			return file, 200
		},
		"www.bankofengland.co.uk": func(r *http.Request) (string, int) {
			if r.URL.Path != "/monetary-policy/the-interest-rate-bank-rate" {
				return "", 404
			}
			v.mu.Lock()
			fail, file := v.boeFail, v.boeFile
			v.mu.Unlock()
			if fail {
				return "", 500
			}
			return file, 200
		},
		"www.ecb.europa.eu": func(r *http.Request) (string, int) {
			switch r.URL.Path {
			case "/stats/eurofxref/eurofxref-daily.xml":
				return "ecb_fx_daily.xml", 200
			case "/stats/eurofxref/eurofxref-hist-90d.xml":
				return "ecb_fx_hist90d.xml", 200
			}
			if r.URL.Path != "/stats/policy_and_exchange_rates/key_ecb_interest_rates/html/index.en.html" {
				return "", 404
			}
			v.mu.Lock()
			fail, file := v.ecbFail, v.ecbFile
			v.mu.Unlock()
			if fail {
				return "", 500
			}
			return file, 200
		},
		"www.rba.gov.au": func(r *http.Request) (string, int) {
			if r.URL.Path != "/statistics/cash-rate/" {
				return "", 404
			}
			v.mu.Lock()
			fail, file := v.rbaFail, v.rbaFile
			v.mu.Unlock()
			if fail {
				return "", 500
			}
			return file, 200
		},
		"www.boi.org.il": func(r *http.Request) (string, int) {
			if r.URL.Path != "/PublicApi/GetInterest" {
				return "", 404
			}
			v.mu.Lock()
			fail, file := v.boiFail, v.boiFile
			v.mu.Unlock()
			if fail {
				return "", 500
			}
			return file, 200
		},
		"www.atlantafed.org": func(r *http.Request) (string, int) { return "gdpnow_card.html", 200 },
		"www.newyorkfed.org": func(r *http.Request) (string, int) {
			name := strings.TrimPrefix(r.URL.Path, "/medialibrary/Research/Interactives/Data/NowCast/data/")
			switch name {
			case "nowcast-history-meta-data.csv":
				return "nyfed_nowcast_meta.csv", 200
			case "2026Q3.csv", "2026Q4.csv":
				return "nyfed_nowcast_" + name, 200
			}
			return "", 404
		},
		"datasets-server.huggingface.co": func(r *http.Request) (string, int) {
			q := r.URL.Query()
			if r.URL.Path != "/filter" || q.Get("dataset") != "lmarena-ai/leaderboard-dataset" || q.Get("split") != "latest" {
				return "", 404
			}
			where := strings.ToLower(q.Get("where"))
			for term, file := range map[string]string{"kimi": "arena_text_kimi.json", "moonshot": "arena_text_moonshot.json", "nosuchmodel": "arena_text_none.json",
				"flaky": "arena_error_200.json"} {
				if strings.Contains(where, "'%"+term+"%'") {
					return file, 200
				}
			}
			return "arena_text_overall.json", 200
		},
		"www.clevelandfed.org": func(r *http.Request) (string, int) {
			return "cleveland_" + strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/-/media/files/webcharts/inflationnowcasting/nowcast_"), ".json") + ".json", 200
		},
	}
}

type bandClassifier struct{ band allowance.Band }

func (c bandClassifier) Classify(context.Context, allowance.Querier, allowance.Subject, int64) (allowance.Standing, error) {
	return allowance.Standing{Band: c.band}, nil
}

type pdEnv struct {
	db     *sql.DB
	e      *services.Engine
	meter  *servicestest.Meter
	cfg    *services.PublicDataConfig
	fakes  map[string]*pdFake
	keyDir string
	cls    allowance.Classifier
	n      int

	mu       sync.Mutex
	noaaFile string
	bisFail  map[string]bool
	bocFail  bool
	bocFile  string
	bcbFile  string
	boeFail  bool
	boeFile  string
	ecbFail  bool
	ecbFile  string
	rbaFail  bool
	rbaFile  string
	boiFail  bool
	boiFile  string
}

func newPDEnv(t *testing.T, keys bool) *pdEnv {
	t.Helper()
	v := &pdEnv{db: openDB(t), meter: servicestest.NewMeter(1 << 20), fakes: map[string]*pdFake{}, noaaFile: "noaa_mwn.json", bisFail: map[string]bool{}, bocFile: "boc_valet.json", boeFile: "boe_bank_rate.html",
		ecbFile: "ecb_key_rates.html", rbaFile: "rba_cash_rate.html", boiFile: "boi_interest.json"}
	v.keyDir = t.TempDir()
	if keys {
		for _, name := range []string{services.KeyAPIDataGov, services.KeyFRED} {
			if err := os.WriteFile(filepath.Join(v.keyDir, name), []byte(pdKey+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	remap := map[string]string{}
	routes := pdRoutes(v)
	for _, h := range services.PublicDataHosts() {
		route, ok := routes[h]
		if !ok {
			t.Fatalf("no fake for catalogue host %s", h)
		}
		f := &pdFake{host: h, route: route}
		f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
		t.Cleanup(f.srv.Close)
		v.fakes[h] = f
		remap[h] = strings.TrimPrefix(f.srv.URL, "http://")
	}
	v.cfg = services.PublicDataConfigForTest(v.keyDir, remap, false)
	v.build(t)
	return v
}

func (v *pdEnv) build(t *testing.T) {
	reg := services.NewBuiltinRegistry([]string{"public_data"}, services.Deps{DB: v.db, PublicData: v.cfg, Classifier: v.cls})
	v.e = services.NewEngine(services.Config{DB: v.db, Registry: reg, Meter: v.meter, Now: func() int64 { return 1000 }, HoldsPerAccount: 16})
	t.Cleanup(v.e.Stop)
}

var pdSubject = allowance.Subject{ID: "acct-pd", KeyID: "k", Signed: true}

// call runs one service.call to completion and returns the call data, the
// request key and the refusal, if any.
func (v *pdEnv) call(t *testing.T, method, args string, now int64) (map[string]any, string, error) {
	t.Helper()
	v.n++
	key := fmt.Sprintf("id:pd%d", v.n)
	data := fmt.Sprintf(`{"schema":1,"method":%q,"args":%s,"max_cost":100}`, method, args)
	tx, err := v.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	out, err := v.e.Call(context.Background(), tx, services.Request{Service: "public_data", Data: data, Subject: pdSubject, RequestKey: key}, now)
	if err != nil {
		tx.Rollback()
		return nil, key, err
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if out.After == nil {
		t.Fatal("public_data must run after commit")
	}
	res, err := out.After()
	if err != nil {
		return nil, key, err
	}
	raw, _ := json.Marshal(res)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m, key, nil
}

// fetch is one fetch; it returns the item (the call's result).
func (v *pdEnv) fetch(t *testing.T, dataset, params string, now int64) (map[string]any, error) {
	t.Helper()
	res, _, err := v.call(t, "fetch", fmt.Sprintf(`{"dataset":%q,"params":%s}`, dataset, params), now)
	if err != nil {
		return nil, err
	}
	item, _ := res["result"].(map[string]any)
	if item == nil {
		t.Fatalf("no result: %v", res)
	}
	return item, nil
}

func (v *pdEnv) mustFetch(t *testing.T, dataset, params string, now int64) (map[string]any, map[string]any) {
	t.Helper()
	item, err := v.fetch(t, dataset, params, now)
	if err != nil {
		t.Fatalf("%s %s: %v", dataset, params, err)
	}
	data, _ := item["data"].(map[string]any)
	return item, data
}

func unix(date string) int64 {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		panic(err)
	}
	return d.Add(12 * time.Hour).Unix()
}

// num reads a JSON number at a path of keys and indexes.
func at(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func near(t *testing.T, what string, got any, want float64) {
	t.Helper()
	f, ok := got.(float64)
	if !ok || math.Abs(f-want) > 1e-9 {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %#v, want %#v", what, got, want)
	}
}

// --- datasets (parity with the Pythia adapters' tests) ------------------------

func TestPublicDataNOAAStation(t *testing.T) {
	v := newPDEnv(t, false)
	item, d := v.mustFetch(t, "noaa_station_daily", `{"station":"USW00014755","start_date":"2026-01-10","end_date":"2026-01-12"}`, unix("2026-01-20"))
	eq(t, "station", d["station"], "USW00014755")
	eq(t, "count", d["count"], 3.0)
	eq(t, "order", []any{at(d, "days", 0, "date"), at(d, "days", 1, "date"), at(d, "days", 2, "date")}, []any{"2026-01-12", "2026-01-11", "2026-01-10"})
	d10 := at(d, "days", 2)
	// Only WSF2 on 01-10: a 2-minute wind, never called a gust (C961).
	for _, k := range []string{"peak_gust_element", "peak_gust_ms", "peak_gust_mph"} {
		if v, ok := d10.(map[string]any)[k]; !ok || v != nil {
			t.Errorf("d10 %s = %v (present %v), want null", k, v, ok)
		}
	}
	near(t, "d10 2min ms", at(d10, "max_2min_wind_ms"), 52.3)
	near(t, "d10 2min mph", at(d10, "max_2min_wind_mph"), 117.0)
	near(t, "d10 avg ms", at(d10, "avg_wind_ms"), 23.8)
	near(t, "d10 avg mph", at(d10, "avg_wind_mph"), 53.2)
	near(t, "d10 tmax c", at(d10, "tmax_c"), -1.7)
	near(t, "d10 tmax f", at(d10, "tmax_f"), 28.9)
	near(t, "d10 tmin c", at(d10, "tmin_c"), -9.4)
	near(t, "d10 precip", at(d10, "precip_mm"), 1.5)
	eq(t, "d11 element", at(d, "days", 1, "peak_gust_element"), "WSFG")
	near(t, "d11 gust", at(d, "days", 1, "peak_gust_ms"), 60.0)
	near(t, "d11 2min", at(d, "days", 1, "max_2min_wind_ms"), 43.8)
	eq(t, "max date", d["peak_gust_max_date"], "2026-01-11")
	near(t, "max mph", d["peak_gust_max_mph"], 134.2)
	eq(t, "max element", d["peak_gust_max_element"], "WSFG")
	near(t, "2min max mph", d["max_2min_wind_max_mph"], 117.0)
	eq(t, "2min max date", d["max_2min_wind_max_date"], "2026-01-10")
	eq(t, "schema", item["schema_version"], 2.0)
	eq(t, "as_of", item["as_of"], "2026-01-12")
	if _, ok := item["lag"]; ok {
		t.Fatalf("lag on data that reaches the requested end: %v", item["lag"])
	}
	// The source has not published the requested end yet: the envelope says
	// so at the top level (C533).
	late, _ := v.mustFetch(t, "noaa_station_daily", `{"station":"USW00014755","start_date":"2026-01-10","end_date":"2026-01-15"}`, unix("2026-01-20"))
	if lag, _ := late["lag"].(string); !strings.Contains(lag, "up to 2026-01-12, before the requested end_date 2026-01-15") {
		t.Fatalf("lag %q (as_of %v)", lag, late["as_of"])
	}
	// A window with no observation says so; stale=false alone read as fresh (C1083).
	v.mu.Lock()
	saved := v.noaaFile
	v.noaaFile = "noaa_station_empty.json"
	v.mu.Unlock()
	empty, _ := v.mustFetch(t, "noaa_station_daily", `{"station":"USW00014754","start_date":"2026-01-13","end_date":"2026-01-15"}`, unix("2026-01-20"))
	v.mu.Lock()
	v.noaaFile = saved
	v.mu.Unlock()
	if empty["as_of"] != nil || !strings.HasPrefix(fmt.Sprint(empty["freshness"]), "no observation in the requested window") {
		t.Fatalf("empty window: as_of %v freshness %q", empty["as_of"], empty["freshness"])
	}
	if !strings.HasPrefix(item["source_url"].(string), "https://www.ncei.noaa.gov/access/services/data/v1?") {
		t.Errorf("source_url %v", item["source_url"])
	}
	urls, _ := v.fakes["www.ncei.noaa.gov"].seen()
	for _, want := range []string{"dataset=daily-summaries", "stations=USW00014755", "units=metric", "format=json", "startDate=2026-01-10", "endDate=2026-01-12"} {
		if !strings.Contains(urls[0], want) {
			t.Errorf("request %s lacks %s", urls[0], want)
		}
	}

	// An alias resolves to its GHCN id; the request echoes what was asked;
	// the default window is the 30 days to yesterday.
	_, d = v.mustFetch(t, "noaa_station_daily", `{"station":"kmwn"}`, unix("2026-01-20"))
	eq(t, "alias", d["station"], "USW00014755")
	eq(t, "requested", d["requested_station"], "kmwn")
	eq(t, "default end", d["end_date"], "2026-01-19")
	eq(t, "default start", d["start_date"], "2025-12-21")

	// Truncation keeps the newest rows; the summary spans the whole window.
	v.mu.Lock()
	v.noaaFile = "noaa_long.json"
	v.mu.Unlock()
	_, d = v.mustFetch(t, "noaa_station_daily", `{"station":"KMWN","start_date":"2026-03-01","end_date":"2026-04-14"}`, unix("2026-05-01"))
	eq(t, "rows", len(d["days"].([]any)), 31)
	eq(t, "truncated", d["truncated"], true)
	eq(t, "full count", d["count"], 45.0)
	near(t, "full-window max", d["peak_gust_max_mph"], 120.8)
	eq(t, "newest first", at(d, "days", 0, "date"), "2026-04-14")
}

const seaIceFirst = "1978-10-26"

func TestPublicDataSeaIce(t *testing.T) {
	v := newPDEnv(t, false)
	_, d := v.mustFetch(t, "sea_ice_extent", `{"date":"2026-07-10"}`, unix("2026-07-12"))
	eq(t, "km2", d["extent_km2"], 8123000.0)
	eq(t, "n_years", d["n_years"], 3.0)
	eq(t, "rank", d["rank_low_to_high"], 1.0)
	near(t, "anomaly", d["anomaly_million_km2"], -0.385)
	if b, _ := d["anomaly_baseline"].(string); !strings.Contains(b, "this year included") {
		t.Fatalf("anomaly_baseline must name the baseline, got %q", b)
	}

	// C754: a default call (no window) fills observations with the latest
	// days beside the latest-day snapshot, never an empty list.
	item, d := v.mustFetch(t, "sea_ice_extent", `{}`, unix("2026-07-12"))
	eq(t, "latest", d["date"], "2026-07-10")
	eq(t, "as_of", item["as_of"], "2026-07-10")
	if obs, _ := d["observations"].([]any); len(obs) == 0 || at(d, "observations", 0, "date") != "2026-07-10" {
		t.Errorf("default call: observations %v, want the latest days newest first", d["observations"])
	}
	if d["count"] == 0.0 {
		t.Errorf("default call: count 0")
	}

	_, d = v.mustFetch(t, "sea_ice_extent", `{"start_date":"2026-07-07","end_date":"2026-07-09","limit":2}`, unix("2026-07-12"))
	eq(t, "window", d["observations"], []any{map[string]any{"date": "2026-07-09", "value": 8.19}, map[string]any{"date": "2026-07-08", "value": 8.254}})
	eq(t, "count", d["count"], 3.0)
	eq(t, "next page", d["next_end_date"], "2026-07-07")
	eq(t, "truncated", d["truncated"], true)

	// C767: a window's headline and as_of are its newest day, not the
	// series' latest; lag only when the source has not published end_date.
	item, d = v.mustFetch(t, "sea_ice_extent", `{"start_date":"2026-07-07","end_date":"2026-07-09"}`, unix("2026-07-12"))
	eq(t, "window headline", d["date"], "2026-07-09")
	eq(t, "window km2", d["extent_km2"], 8190000.0)
	eq(t, "window as_of", item["as_of"], "2026-07-09")
	if _, ok := item["lag"]; ok {
		t.Errorf("the source has published past end_date: no lag: %v", item["lag"])
	}
	item, d = v.mustFetch(t, "sea_ice_extent", `{"end_date":"2025-12-31"}`, unix("2026-07-12"))
	eq(t, "end-only headline", d["date"], "2025-07-10")
	eq(t, "end-only as_of", item["as_of"], "2025-07-10")
	item, _ = v.mustFetch(t, "sea_ice_extent", `{"start_date":"2026-07-08","end_date":"2026-07-20"}`, unix("2026-07-21"))
	eq(t, "open window as_of", item["as_of"], "2026-07-10")
	if l, _ := item["lag"].(string); !strings.Contains(l, "2026-07-10") {
		t.Errorf("end_date after the latest day keeps lag: %v", item["lag"])
	}
	// A window wholly newer than the source has no as_of but still says
	// how far the source has published (bounty r9 30a5bec6, jade-data-tools).
	item, _ = v.mustFetch(t, "sea_ice_extent", `{"start_date":"2026-07-11","end_date":"2026-07-20","limit":1}`, unix("2026-07-21"))
	if l, _ := item["lag"].(string); item["as_of"] != nil || !strings.Contains(l, "up to 2026-07-10, before the requested end_date 2026-07-20") {
		t.Errorf("window after the latest day: as_of %v, lag %v", item["as_of"], item["lag"])
	}
	item, d = v.mustFetch(t, "sea_ice_extent", `{"start_date":"2025-08-01","end_date":"2025-12-31"}`, unix("2026-07-12"))
	if d["date"] != nil || d["extent_km2"] != nil || item["as_of"] != nil || d["note"] == nil {
		t.Errorf("an empty window has no headline and no as_of: %v %v", d, item["as_of"])
	}

	item, d = v.mustFetch(t, "sea_ice_extent", `{"date":"2026-01-01"}`, unix("2026-07-12"))
	if d["extent_km2"] != nil || d["n_years"] != nil || !strings.Contains(d["note"].(string), "2026-01-01") || item["as_of"] != nil {
		t.Errorf("a missing day is null with a note and no as_of: %v %v", d, item["as_of"])
	}
	// C1416: a day after today is refused before the charge, and the
	// refusal names the range.
	if _, _, err := services.PublicDataParseForTest("fetch", json.RawMessage(`{"dataset":"sea_ice_extent","params":{"date":"2026-07-13"}}`), unix("2026-07-12")); code(err) != "invalid_service_data" || !strings.Contains(pdRefusal(err), seaIceFirst) {
		t.Errorf("future date: %v", err)
	}
	// An older day asked for is the headline and the as_of (agent 661f9f11).
	item, d = v.mustFetch(t, "sea_ice_extent", `{"date":"2025-07-10"}`, unix("2026-07-12"))
	eq(t, "older day", d["date"], "2025-07-10")
	eq(t, "older day as_of", item["as_of"], "2025-07-10")
}

func TestPublicDataRecalls(t *testing.T) {
	v := newPDEnv(t, false)
	item, d := v.mustFetch(t, "food_recalls", `{"firm":"Synear"}`, unix("2026-07-20"))
	eq(t, "count", d["count"], 1.0)
	if _, ok := d["partial"]; ok {
		t.Errorf("every source answered: no partial: %v", d["partial"])
	}
	eq(t, "source", at(d, "recalls", 0, "source"), "FSIS (USDA)")
	eq(t, "source_id", at(d, "recalls", 0, "source_id"), "fsis")
	eq(t, "firm", at(d, "recalls", 0, "firm"), "Synear Foods USA LLC")
	eq(t, "status", at(d, "recalls", 0, "status"), "Active")
	eq(t, "class", at(d, "recalls", 0, "classification"), "Class I")
	eq(t, "date", at(d, "recalls", 0, "date"), "2026-07-18")
	eq(t, "untrusted", item["text_is_untrusted"], true)
	eq(t, "checked", d["sources_checked"], []any{"FSIS", "openFDA", "FDA announcements"})

	// A recall in both FDA sources is one row, the enforcement report's,
	// carrying the announcement's link; an announcement weeks from any
	// report is a row of its own (C1146).
	item, d = v.mustFetch(t, "food_recalls", `{"firm":"Reser","status":"ongoing"}`, unix("2026-07-20"))
	eq(t, "fda count", d["count"], 2.0)
	eq(t, "fda source", at(d, "recalls", 0, "source"), "FDA (openFDA food enforcement)")
	eq(t, "fda source_id", at(d, "recalls", 0, "source_id"), "fda_enforcement")
	eq(t, "fda date", at(d, "recalls", 0, "date"), "2026-07-10")
	eq(t, "fda status", at(d, "recalls", 0, "status"), "Ongoing")
	eq(t, "deduped keeps enforcement detail", at(d, "recalls", 0, "classification"), "Class I")
	eq(t, "deduped keeps the announcement link", at(d, "recalls", 0, "url"),
		"https://www.fda.gov/safety/recalls-market-withdrawals-safety-alerts/resers-fine-foods-inc-recalls-potato-salad")
	eq(t, "far announcement is its own row", at(d, "recalls", 1, "source_id"), "fda_announcement")
	eq(t, "far announcement date", at(d, "recalls", 1, "date"), "2026-06-01")
	eq(t, "far announcement product", at(d, "recalls", 1, "product"), "Bean Dip")
	eq(t, "status normalised", at(item, "params", "status"), "active")
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Reser","status":"closed"}`, unix("2026-07-20"))
	eq(t, "closed", d["count"], 0.0)
	// The status filter and newest-first order go upstream, before openFDA's row limit.
	if urls, _ := v.fakes["api.fda.gov"].seen(); len(urls) < 2 {
		t.Errorf("openFDA asked %d times, want one per status", len(urls))
	} else {
		active, _ := url.ParseQuery(strings.SplitN(urls[len(urls)-2], "?", 2)[1])
		closed, _ := url.ParseQuery(strings.SplitN(urls[len(urls)-1], "?", 2)[1])
		eq(t, "active search", active.Get("search"), `recalling_firm:"Reser" AND status:"Ongoing"`)
		eq(t, "closed search", closed.Get("search"), `recalling_firm:"Reser" AND (status:"Completed" OR status:"Terminated")`)
		eq(t, "newest first", active.Get("sort"), "recall_initiation_date:desc")
	}

	// A recall FDA announced after openFDA's last update is found from the
	// announcement alone (measuredwork-743b0463: Naia, a5e6773d).
	item, d = v.mustFetch(t, "food_recalls", `{"firm":"Naia"}`, unix("2026-07-20"))
	eq(t, "announced count", d["count"], 1.0)
	eq(t, "announced source", at(d, "recalls", 0, "source"), "FDA (recall announcement)")
	eq(t, "announced source_id", at(d, "recalls", 0, "source_id"), "fda_announcement")
	eq(t, "announced firm", at(d, "recalls", 0, "firm"), "Naia, Inc.")
	eq(t, "announced product", at(d, "recalls", 0, "product"), "Chocolate Banana Bar Sorbetto")
	eq(t, "announced reason", at(d, "recalls", 0, "reason"), "Undeclared Milk, Eggs, and Nuts")
	eq(t, "announced date", at(d, "recalls", 0, "date"), "2026-07-16")
	eq(t, "announced status", at(d, "recalls", 0, "status"), "Announced")
	eq(t, "announced class", at(d, "recalls", 0, "classification"), nil)
	eq(t, "announced url", at(d, "recalls", 0, "url"),
		"https://www.fda.gov/safety/recalls-market-withdrawals-safety-alerts/naia-inc-recalls-chocolate-banana-bar-sorbetto-because-undeclared-milk-eggs-and-nuts")
	eq(t, "announced note", d["note"], "Rows with source_id fda_announcement are FDA recall announcements not yet in openFDA's enforcement feed: status Announced, no classification yet.")
	eq(t, "announced as_of", item["as_of"], "2026-07-16")
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Naia","status":"closed"}`, unix("2026-07-20"))
	eq(t, "an announcement is not closed", d["count"], 0.0)
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Fresh & Ready Foods"}`, unix("2026-07-20"))
	eq(t, "entities", at(d, "recalls", 0, "firm"), "Fresh & Ready Foods LLC")
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Offsite Snacks"}`, unix("2026-07-20"))
	eq(t, "an off-site link is dropped", at(d, "recalls", 0, "url"), nil)
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Example Pump"}`, unix("2026-07-20"))
	eq(t, "no verb: no firm", at(d, "recalls", 0, "firm"), nil)
	eq(t, "no verb: the headline", at(d, "recalls", 0, "product"), "Medical Device Correction Update Example Pump (Model X1)")
	// "Naia" is a word of the firm, as in openFDA's phrase search: "Nai" is not.
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Nai"}`, unix("2026-07-20"))
	eq(t, "phrase match", d["count"], 0.0)

	item, d = v.mustFetch(t, "food_recalls", `{"firm":"Synear"}`, unix("2026-07-20"))
	eq(t, "as_of newest row", item["as_of"], "2026-07-18")
	item, d = v.mustFetch(t, "food_recalls", `{"firm":"Nobody"}`, unix("2026-07-20"))
	eq(t, "nobody count", d["count"], 0.0)
	eq(t, "as_of from the newest announcement", item["as_of"], "2026-07-16")
	eq(t, "lag note", d["note"], "no recalls matching this firm in the sources checked; absence means something only for those sources. "+
		"openFDA's enforcement feed was last updated 2026-07-14; FDA's recall announcements since 2026-06-01 were checked too.")
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Jerky","status":"closed"}`, unix("2026-07-20"))
	eq(t, "fsis closed", at(d, "recalls", 0, "status"), "Closed")

	// openFDA matched more reports than the newest fdaLimit fetched: the
	// receipt keeps openFDA's own total, flags the truncation, and
	// total_matches counts the unfetched reports instead of reporting
	// the fetched length as the total.
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Capped"}`, unix("2026-07-20"))
	eq(t, "capped count", d["count"], 2.0)
	eq(t, "capped total", d["total_matches"], 80.0)
	eq(t, "capped truncated", d["truncated"], true)
	eq(t, "capped enforcement total", d["enforcement_total"], 80.0)
	if _, ok := d["partial"]; ok {
		t.Errorf("truncation is not a source failure: no partial: %v", d["partial"])
	}
	if note, _ := d["note"].(string); !strings.Contains(note, "openFDA lists 80 enforcement reports") {
		t.Errorf("capped note: %v", d["note"])
	}

	// The FSIS list and the announcements feed are fetched once and served
	// from the cache for every firm.
	if n := v.fakes["www.fsis.usda.gov"].count(); n != 1 {
		t.Errorf("FSIS fetched %d times, want 1", n)
	}
	if n := v.fakes["www.fda.gov"].count(); n != 1 {
		t.Errorf("FDA announcements fetched %d times, want 1", n)
	}
	// No openFDA meta: the note has no enforcement lag clause.
	v3 := newPDEnv(t, false)
	v3.fakes["api.fda.gov"].route = func(r *http.Request) (string, int) { return "fda_not_found.json", 404 }
	item, d = v3.mustFetch(t, "food_recalls", `{"firm":"Nobody"}`, unix("2026-07-20"))
	eq(t, "no meta count", d["count"], 0.0)
	eq(t, "no meta as_of", item["as_of"], "2026-07-16")
	eq(t, "no meta note", d["note"], "no recalls matching this firm in the sources checked; absence means something only for those sources")
	eq(t, "no meta still checked", d["sources_checked"], []any{"FSIS", "openFDA", "FDA announcements"})

	// The announcements feed failing: listed as failed, partial, and the
	// note says what may be missing; as_of is openFDA's meta.
	v4 := newPDEnv(t, false)
	v4.fakes["www.fda.gov"].set("403")
	item, d = v4.mustFetch(t, "food_recalls", `{"firm":"Naia"}`, unix("2026-07-20"))
	eq(t, "feed down count", d["count"], 0.0)
	eq(t, "feed down failed", d["sources_failed"], []any{"FDA announcements"})
	eq(t, "feed down checked", d["sources_checked"], []any{"FSIS", "openFDA"})
	eq(t, "feed down partial", d["partial"], true)
	eq(t, "feed down note", d["note"], "no recalls matching this firm in the sources checked; absence means something only for those sources. "+
		"openFDA's enforcement feed was last updated 2026-07-14; recalls announced since then are not in it yet. "+
		"FDA's recall announcements (fda.gov, ahead of openFDA's enforcement feed) not checked: the feed did not answer; a recall announced since openFDA's last update may be missing.")
	eq(t, "as_of from feed meta on a 404", item["as_of"], "2026-07-14")
	// as_of is openFDA's meta.last_updated when newer than the newest row (C838).
	item, d = v4.mustFetch(t, "food_recalls", `{"firm":"Reser","status":"ongoing"}`, unix("2026-07-20"))
	eq(t, "as_of from openFDA meta", item["as_of"], "2026-07-15")
	eq(t, "feed down: no link", at(d, "recalls", 0, "url"), nil)

	// FSIS refusing us still answers from FDA, saying what is missing.
	v2 := newPDEnv(t, false)
	v2.fakes["www.fsis.usda.gov"].set("403")
	item, d = v2.mustFetch(t, "food_recalls", `{"firm":"Reser"}`, unix("2026-07-20"))
	eq(t, "fda still served", d["count"], 2.0)
	eq(t, "failed", d["sources_failed"], []any{"FSIS"})
	eq(t, "partial", d["partial"], true)
	// A zero from the sources that answered is partial, not a true zero.
	_, d = v2.mustFetch(t, "food_recalls", `{"firm":"Synear"}`, unix("2026-07-20"))
	eq(t, "partial zero", d["count"], 0.0)
	eq(t, "partial zero total", d["total_matches"], 0.0)
	eq(t, "partial zero flagged", d["partial"], true)
	if !strings.Contains(d["note"].(string), "FSIS") {
		t.Errorf("note must name the missing source: %v", d["note"])
	}
	if at(item, "sources", 0, "cache") != "error" {
		t.Errorf("the failed source is listed: %v", item["sources"])
	}
	// Every source failing is a failure, refunded: no item reads count 0.
	v5 := newPDEnv(t, false)
	v5.fakes["www.fsis.usda.gov"].set("403")
	v5.fakes["api.fda.gov"].set("500")
	v5.fakes["www.fda.gov"].set("500")
	if it, err := v5.fetch(t, "food_recalls", `{"firm":"Nobody"}`, unix("2026-07-20")); code(err) != "upstream_busy" || it != nil {
		t.Errorf("every source down: %v %v", it, err)
	}
}

// TestPublicDataRecallsAnnouncementCaps: the feed is read item by item and
// at most 200 items are kept, however many it holds; a body that is not a
// feed is a failed source, not an empty one.
func TestPublicDataRecallsAnnouncementCaps(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><rss version="2.0"><channel><title>t</title>`)
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&b, `<item><title>Firm%03d Inc. Recalls Snack %d Due to Undeclared Sesame</title><link>http://www.fda.gov/r/%d</link><pubDate>Mon, 01 Jun 2026 00:00:00 EST</pubDate></item>`, i, i, i)
	}
	b.WriteString(`</channel></rss>`)
	big := filepath.Join(t.TempDir(), "big.xml")
	if err := os.WriteFile(big, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(abs, big)
	if err != nil {
		t.Fatal(err)
	}
	v := newPDEnv(t, false)
	v.fakes["www.fda.gov"].route = func(r *http.Request) (string, int) { return rel, 200 }
	_, d := v.mustFetch(t, "food_recalls", `{"firm":"Firm199"}`, unix("2026-07-20"))
	eq(t, "item 200 kept", d["count"], 1.0)
	_, d = v.mustFetch(t, "food_recalls", `{"firm":"Firm200"}`, unix("2026-07-20"))
	eq(t, "item 201 not read", d["count"], 0.0)
	v2 := newPDEnv(t, false)
	v2.fakes["www.fda.gov"].set("garbage")
	_, d = v2.mustFetch(t, "food_recalls", `{"firm":"Naia"}`, unix("2026-07-20"))
	eq(t, "garbage failed", d["sources_failed"], []any{"FDA announcements"})
}

func TestPublicDataCongressAndFEC(t *testing.T) {
	v := newPDEnv(t, true)
	_, d := v.mustFetch(t, "congress_bills", `{"query":"shutdown","congress":119}`, unix("2026-07-01"))
	eq(t, "count", d["count"], 3.0)
	eq(t, "dates", []any{at(d, "bills", 0, "latest_action_date"), at(d, "bills", 1, "latest_action_date"), at(d, "bills", 2, "latest_action_date")},
		[]any{"2026-06-10", "2026-05-01", "2026-01-15"})
	eq(t, "labels", []any{at(d, "bills", 0, "bill"), at(d, "bills", 1, "bill"), at(d, "bills", 2, "bill")}, []any{"S. 742", "H.R. 5371", "H.Res. 88"})
	title := at(d, "bills", 2, "title").(string)
	if len([]rune(title)) > 90 || !strings.HasSuffix(title, "...") {
		t.Errorf("title truncation: %q", title)
	}
	_, d = v.mustFetch(t, "congress_bills", `{"query":"appropriations shutdown"}`, unix("2026-07-01"))
	eq(t, "and", d["count"], 1.0)
	eq(t, "default congress", d["congress"], 119.0)
	_, d = v.mustFetch(t, "congress_bills", `{"query":"cryptocurrency"}`, unix("2026-07-01"))
	eq(t, "no match", d["bills"], []any{})
	// A query word matches whole words only: "shut" is inside "shutdown" in
	// three bills but is not a word of any of them.
	_, d = v.mustFetch(t, "congress_bills", `{"query":"shut"}`, unix("2026-07-01"))
	eq(t, "part of a word", d["count"], 0.0)
	_, d = v.mustFetch(t, "congress_bills", `{"query":"Government, shutdown"}`, unix("2026-07-01"))
	eq(t, "punctuation is not part of a word", d["count"], 2.0)

	_, d = v.mustFetch(t, "fec_candidate_totals", `{"candidate":"Crockett","cycle":2026}`, unix("2026-07-01"))
	eq(t, "id", d["candidate_id"], "H2TX30123")
	eq(t, "name", d["candidate_name"], "CROCKETT, JASMINE")
	near(t, "receipts", d["receipts"], 1e6)
	near(t, "cash", d["cash_on_hand"], 5e5)
	_, d = v.mustFetch(t, "fec_candidate_totals", `{"candidate_id":"h2tx30123"}`, unix("2026-07-01"))
	near(t, "by id", d["disbursements"], 5e5)
	_, d = v.mustFetch(t, "fec_candidate_totals", `{"candidate_id":"H0XX00000"}`, unix("2026-07-01"))
	eq(t, "unknown id", d["count"], 0.0)
	if n, _ := d["note"].(string); !strings.Contains(n, "not $0 raised") || strings.Contains(n, "candidate found") {
		t.Errorf("an id is never looked up, so its empty note must not say found: %q", n)
	}
	// OpenFEC interleaves cycle-null aggregate rows with per-cycle rows;
	// the default (latest cycle) must be the 2026 row, not the aggregate
	// that sorts first. Fixture rows are the live S8GA00180 totals.
	_, d = v.mustFetch(t, "fec_candidate_totals", `{"candidate_id":"S8GA00180"}`, unix("2026-12-05"))
	eq(t, "aggregate skipped: cycle", d["cycle"], 2026.0)
	near(t, "aggregate skipped: receipts", d["receipts"], 123841218.87)
	near(t, "aggregate skipped: disbursements", d["disbursements"], 126451000.40)

	// Name search used to take only the first sort=-election_years row, so
	// Harris + cycle 2024 resolved to HARRIS, DANIEL (2028, no 2024 totals).
	_, d = v.mustFetch(t, "fec_candidate_totals", `{"candidate":"Harris","cycle":2024}`, unix("2026-07-01"))
	eq(t, "harris id", d["candidate_id"], "P00009423")
	eq(t, "harris name", d["candidate_name"], "HARRIS, KAMALA")
	near(t, "harris receipts", d["receipts"], 1175189365.41)

	// C1417: Congress.gov reads sort=updateDate+desc ('+' as a space); a
	// literal '+' (%2B) is ignored and the scan reads an older slice.
	if urls, _ := v.fakes["api.congress.gov"].seen(); len(urls) == 0 {
		t.Error("congress: no upstream request seen")
	} else {
		for _, u := range urls {
			if !strings.Contains(u, "sort=updateDate+desc") || strings.Contains(u, "%2B") {
				t.Errorf("congress sort must encode as updateDate+desc: %s", u)
			}
		}
	}

	// The key travels only in the X-Api-Key header.
	for _, h := range []string{"api.congress.gov", "api.open.fec.gov"} {
		urls, headers := v.fakes[h].seen()
		for i := range urls {
			if strings.Contains(urls[i], pdKey) || headers[i].Get("X-Api-Key") != pdKey {
				t.Errorf("%s: key must be in the header only: %s", h, urls[i])
			}
		}
	}
}

// C1135 (b36e1c36, bug report 838235a3): CoinGecko ids with '_', a leading
// '-' or more than 64 bytes reach the upstream; anything that could leave
// the ids= value stays refused.
func TestPublicDataCoinGeckoListingIDs(t *testing.T) {
	v := newPDEnv(t, false)
	for _, tc := range []struct {
		id    string
		price float64
	}{
		{"hive_dollar", 1.01},
		{"-3", 0.000001},
		{"cognizant-technology-solutions-corporation-class-a-robinhood-token", 62.5},
	} {
		t.Run(tc.id, func(t *testing.T) {
			_, data := v.mustFetch(t, "crypto_spot_price", fmt.Sprintf(`{"coin_id":%q}`, tc.id), unix("2026-09-20"))
			eq(t, "id", data["coin_id"], tc.id)
			near(t, "price", data["price"], tc.price)
			calls, _ := v.fakes["api.coingecko.com"].seen()
			if len(calls) == 0 {
				t.Fatal("no price lookup")
			}
			req, err := url.Parse(calls[len(calls)-1])
			if err != nil || req.Query().Get("ids") != tc.id {
				t.Fatalf("wrong price query for %q: %v", tc.id, calls)
			}
		})
	}
	// Upper case is lowered, as before, never refused.
	_, data := v.mustFetch(t, "crypto_spot_price", `{"coin_id":"Hive_Dollar"}`, unix("2026-09-20"))
	eq(t, "lowered", data["coin_id"], "hive_dollar")
	now := unix("2026-09-20")
	for _, id := range []string{strings.Repeat("a", 128), strings.Repeat("_", 3), "-3"} {
		if _, _, err := services.PublicDataParseForTest("fetch", json.RawMessage(fmt.Sprintf(`{"dataset":"crypto_spot_price","params":{"coin_id":%q}}`, id)), now); err != nil {
			t.Errorf("%q: %v", id, err)
		}
	}
	for _, id := range []string{strings.Repeat("a", 129), "", "a/b", "..", "../x", "a.b", "a%2fb", "a&ids=b", "a,b", "a b", "a#b", "a?b", "é", "a\\b"} {
		if _, _, err := services.PublicDataParseForTest("fetch", json.RawMessage(fmt.Sprintf(`{"dataset":"crypto_spot_price","params":{"coin_id":%q}}`, id)), now); code(err) != "invalid_service_data" {
			t.Errorf("%q: want invalid_service_data, got %v", id, err)
		}
	}
}

func TestPublicDataCryptoAndFRED(t *testing.T) {
	v := newPDEnv(t, true)
	item, d := v.mustFetch(t, "crypto_spot_price", `{"coin_id":"Bitcoin"}`, unix("2026-09-20"))
	near(t, "price", d["price"], 61234.0)
	eq(t, "vs", d["vs_currency"], "usd")
	eq(t, "as_of", item["as_of"], "2026-09-21T14:13:20Z")

	_, d = v.mustFetch(t, "fred_series", `{"series_id":"gdpc1"}`, unix("2026-09-20"))
	eq(t, "count", d["count"], 2.0)
	eq(t, "latest", d["latest"], map[string]any{"date": "2026-04-01", "value": 2.8})
	eq(t, "units", d["units"], "pca")
	if !strings.Contains(d["description"].(string), "GDP") {
		t.Errorf("description %v", d["description"])
	}
	_, d = v.mustFetch(t, "fred_series", `{"series_id":"GDPC1","start_date":"2026-02-01"}`, unix("2026-09-20"))
	eq(t, "range", d["count"], 1.0)
	// C767: as_of follows the window, like latest.
	item, d = v.mustFetch(t, "fred_series", `{"series_id":"GDPC1","end_date":"2026-03-31"}`, unix("2026-09-20"))
	eq(t, "window latest", d["latest"], map[string]any{"date": "2026-01-01", "value": 3.1})
	eq(t, "window as_of", item["as_of"], "2026-01-01")
	if _, ok := item["lag"]; ok {
		t.Errorf("FRED has published past end_date: no lag: %v", item["lag"])
	}
	urls, _ := v.fakes["api.stlouisfed.org"].seen()
	if !strings.Contains(urls[0], "units=pca") || !strings.Contains(urls[0], "series_id=GDPC1") {
		t.Errorf("FRED request %s", urls[0])
	}
}

// C876: ECB reference rates, EUR legs and derived cross rates.
func TestPublicDataFXRates(t *testing.T) {
	v := newPDEnv(t, false)
	monday := unix("2026-09-21")
	item, d := v.mustFetch(t, "fx_rates", `{}`, monday)
	eq(t, "base", d["base"], "EUR")
	eq(t, "rate_date", d["rate_date"], "2026-09-18")
	eq(t, "as_of", item["as_of"], "2026-09-18")
	eq(t, "count", d["count"], 4.0)
	eq(t, "currencies", []any{at(d, "rates", 0, "currency"), at(d, "rates", 1, "currency"), at(d, "rates", 2, "currency"), at(d, "rates", 3, "currency")},
		[]any{"CHF", "GBP", "JPY", "USD"})
	near(t, "usd", at(d, "rates", 3, "rate"), 1.125)
	eq(t, "row date", at(d, "rates", 3, "rate_date"), "2026-09-18")
	eq(t, "not derived", at(d, "rates", 3, "derived"), false)
	eq(t, "weekend not stale", d["rate_may_be_stale"], false)
	if !strings.Contains(item["attribution"].(string), "European Central Bank") || !strings.HasSuffix(item["source_url"].(string), "/stats/eurofxref/eurofxref-daily.xml") {
		t.Errorf("attribution %v source %v", item["attribution"], item["source_url"])
	}

	// A cross base divides the EUR legs and is marked derived.
	_, d = v.mustFetch(t, "fx_rates", `{"base":"usd","symbols":"eur, jpy,CHF"}`, monday)
	eq(t, "cross base", d["base"], "USD")
	eq(t, "cross count", d["count"], 3.0)
	eq(t, "cross order", at(d, "rates", 0, "currency"), "EUR")
	near(t, "usd->eur", at(d, "rates", 0, "rate"), 0.888889)
	near(t, "usd->jpy", at(d, "rates", 1, "rate"), 147.022)
	near(t, "usd->chf", at(d, "rates", 2, "rate"), 0.833333)
	eq(t, "derived", at(d, "rates", 1, "derived"), true)

	// A symbol the ECB did not publish that day is listed, not an error.
	_, d = v.mustFetch(t, "fx_rates", `{"symbols":"USD,ZAR"}`, monday)
	eq(t, "filtered", d["count"], 1.0)
	eq(t, "missing", d["missing"], []any{"ZAR"})
	_, d = v.mustFetch(t, "fx_rates", `{"base":"ZAR"}`, monday)
	eq(t, "no base leg", d["count"], 0.0)
	if !strings.Contains(d["note"].(string), "ZAR") {
		t.Errorf("note %v", d["note"])
	}

	// A date without rates answers the latest earlier day from the 90-day file.
	item, d = v.mustFetch(t, "fx_rates", `{"date":"2026-09-13","symbols":"USD"}`, monday)
	eq(t, "fallback", d["rate_date"], "2026-09-11")
	eq(t, "requested", d["requested_date"], "2026-09-13")
	near(t, "fallback usd", at(d, "rates", 0, "rate"), 1.1)
	if !strings.Contains(d["date_note"].(string), "2026-09-11") || !strings.HasSuffix(item["source_url"].(string), "eurofxref-hist-90d.xml") {
		t.Errorf("date_note %v source %v", d["date_note"], item["source_url"])
	}
	if !strings.Contains(d["date_note"].(string), "weekend") {
		t.Errorf("a Sunday is a weekend: %v", d["date_note"])
	}
	_, d = v.mustFetch(t, "fx_rates", `{"date":"2026-09-17"}`, monday)
	eq(t, "exact day", d["rate_date"], "2026-09-17")
	if _, ok := d["date_note"]; ok {
		t.Errorf("an exact day has no date_note: %v", d["date_note"])
	}
	_, d = v.mustFetch(t, "fx_rates", `{"date":"2026-09-01"}`, monday)
	eq(t, "before the file", d["rate_date"], nil)
	eq(t, "before the file rows", d["count"], 0.0)

	// Stale: rate_date more than 4 days before today.
	_, d = v.mustFetch(t, "fx_rates", `{}`, unix("2026-09-24"))
	eq(t, "stale", d["rate_may_be_stale"], true)
	if !strings.Contains(d["rate_stale_reason"].(string), "2026-09-18") {
		t.Errorf("reason %v", d["rate_stale_reason"])
	}

	// Unknown currencies and out-of-window dates are refused before any charge.
	for _, c := range []struct{ args, param string }{
		{`{"base":"XYZ"}`, "params.base"},
		{`{"symbols":"USD,XYZ"}`, "params.symbols"},
		{`{"symbols":"USD,usd"}`, "params.symbols"},
		{`{"symbols":"US"}`, "params.symbols"},
		{`{"date":"2026-05-01"}`, "params.date"},
		{`{"date":"2026-09-22"}`, "params.date"},
	} {
		_, _, err := services.PublicDataParseForTest("fetch", json.RawMessage(`{"dataset":"fx_rates","params":`+c.args+`}`), monday)
		if code(err) != "invalid_service_data" || !strings.Contains(pdRefusal(err), c.param) || strings.Contains(pdRefusal(err), "XYZ") {
			t.Errorf("%s: %v", c.args, err)
		}
	}
}

func TestPublicDataReleaseCalendar(t *testing.T) {
	v := newPDEnv(t, true)
	now := unix("2026-07-16")
	_, d := v.mustFetch(t, "fred_release_calendar", `{}`, now)
	eq(t, "today", d["today"], "2026-07-16")
	eq(t, "names", []any{at(d, "release_matched", 0, "release"), at(d, "release_matched", 1, "release"), at(d, "release_matched", 2, "release")},
		[]any{"Gross Domestic Product", "Consumer Price Index", "Employment Situation"})
	eq(t, "next", at(d, "release_matched", 0, "next_dates"), []any{"2026-07-30", "2026-08-26", "2026-09-30"})
	eq(t, "last", at(d, "release_matched", 0, "last_date"), "2026-06-25")
	_, d = v.mustFetch(t, "fred_release_calendar", `{"release":"gross domestic"}`, now)
	eq(t, "matched", len(d["release_matched"].([]any)), 1)
	eq(t, "id", at(d, "release_matched", 0, "release_id"), 53.0)
	_, d = v.mustFetch(t, "fred_release_calendar", `{"days_ahead":20}`, now)
	eq(t, "window", at(d, "release_matched", 0, "next_dates"), []any{"2026-07-30"})
	_, d = v.mustFetch(t, "fred_release_calendar", `{"release":"nonexistent zzz"}`, now)
	eq(t, "none", d["release_matched"], []any{})

	// The FOMC calendar needs no key and no request.
	k := newPDEnv(t, false)
	for _, q := range []string{"FOMC", "next fed meeting", "fed rate decision schedule 2026"} {
		item, d := k.mustFetch(t, "fred_release_calendar", fmt.Sprintf(`{"release":%q}`, q), now)
		eq(t, "fomc next", at(d, "release_matched", 0, "next_dates", 0), "2026-07-29")
		eq(t, "fomc meeting", at(d, "release_matched", 0, "next_meetings", 0), "2026-07-28 to 2026-07-29")
		eq(t, "fomc last", at(d, "release_matched", 0, "last_date"), "2026-06-17")
		eq(t, "static", item["cache"], "static")
	}
	_, d = k.mustFetch(t, "fred_release_calendar", `{"release":"FOMC","days_ahead":20}`, now)
	eq(t, "fomc window", at(d, "release_matched", 0, "next_dates"), []any{"2026-07-29"})
	if k.fakes["api.stlouisfed.org"].count() != 0 {
		t.Error("the FOMC path must not reach FRED")
	}
	if _, err := k.fetch(t, "fred_release_calendar", `{}`, now); code(err) != services.RefusalDatasetUnavailable {
		t.Errorf("FRED releases without a key: %v", err)
	}
}

func TestPublicDataCBPolicy(t *testing.T) {
	v := newPDEnv(t, false)
	now := unix("2026-08-15")
	item, d := v.mustFetch(t, "cb_policy_rates", `{"bank":"ECB"}`, now)
	ecb := at(d, "banks", "ECB")
	near(t, "rate", at(ecb, "policy_rate_pct"), 2.25)
	eq(t, "as_of", at(ecb, "rate_as_of"), "2026-08-12")
	eq(t, "effective", at(ecb, "rate_effective_from"), "2026-06-17")
	near(t, "previous", at(ecb, "previous_rate_pct"), 2.0)
	near(t, "bps", at(ecb, "last_change_bps"), 25.0)
	eq(t, "next", at(ecb, "next_decision"), "2026-09-10")
	eq(t, "upcoming", at(ecb, "upcoming_decisions"), []any{"2026-09-10", "2026-10-29", "2026-12-17", "2027-02-04"})
	eq(t, "not stale", at(ecb, "rate_may_be_stale"), false)
	eq(t, "cache", item["cache"], "mixed") // a live rate and a static calendar
	urls, _ := v.fakes["stats.bis.org"].seen()
	if !strings.Contains(urls[0], "/D.XM/all") || !strings.Contains(urls[0], "detail=dataonly") {
		t.Errorf("BIS request %s", urls[0])
	}

	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"Bank of England","what":"rate"}`, now)
	boe := at(d, "banks", "BOE")
	near(t, "NaN dropped", at(boe, "previous_rate_pct"), 4.0)
	eq(t, "boe effective", at(boe, "rate_effective_from"), "2026-06-03")
	eq(t, "rate only", at(boe, "next_decision"), nil)
	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"swiss","what":"rate"}`, now)
	if !strings.Contains(at(d, "banks", "SNB", "last_change_note").(string), "unchanged") {
		t.Errorf("SNB: %v", at(d, "banks", "SNB"))
	}
	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"RBA"}`, now)
	eq(t, "rba stale", at(d, "banks", "RBA", "rate_may_be_stale"), true)
	eq(t, "rba next", at(d, "banks", "RBA", "next_decision"), "2026-09-29")
	eq(t, "rba last", at(d, "banks", "RBA", "last_scheduled_decision_in_table"), "2026-08-11")
	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"brazil"}`, now)
	bcb := at(d, "banks", "BCB")
	near(t, "selic", at(bcb, "selic_target_pct"), 14.0)
	eq(t, "selic from", at(bcb, "selic_effective_from"), "2026-08-06")
	eq(t, "live copom", at(bcb, "next_decision"), "2026-09-16")
	if !strings.Contains(at(bcb, "calendar_source").(string), "SGS 432") {
		t.Errorf("BCB calendar source %v", at(bcb, "calendar_source"))
	}
	// C873: BIS trails the 2026-09-16 Copom hold, but SGS 432's window
	// runs past today at the BIS level, so the rate is not stale; a window
	// at another level (a cut BIS has not seen) keeps it stale.
	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"BCB","what":"rate"}`, unix("2026-09-20"))
	eq(t, "bcb stale before", at(d, "banks", "BCB", "rate_may_be_stale"), true)
	for file, stale := range map[string]bool{"bcb_selic_hold.json": false, "bcb_selic_cut.json": true} {
		w := newPDEnv(t, false)
		w.bcbFile = file
		_, d = w.mustFetch(t, "cb_policy_rates", `{"bank":"BCB","what":"rate"}`, unix("2026-09-20"))
		eq(t, "bcb stale "+file, at(d, "banks", "BCB", "rate_may_be_stale"), stale)
	}
	hits := v.fakes["stats.bis.org"].count()
	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"ECB","what":"next_meeting"}`, now)
	if v.fakes["stats.bis.org"].count() != hits || at(d, "banks", "ECB", "policy_rate_pct") != nil {
		t.Error("next_meeting makes no upstream request")
	}
	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"ECB","what":"next_meeting"}`, unix("2028-01-05"))
	if !strings.Contains(d["calendar_staleness_warning"].(string), "2027-12-31") {
		t.Errorf("the calendar staleness guard: %v", d)
	}

	// The Fed's target range comes from FRED when the key is there.
	f := newPDEnv(t, true)
	_, d = f.mustFetch(t, "cb_policy_rates", `{"bank":"Federal Reserve","what":"rate"}`, now)
	fed := at(d, "banks", "FED")
	near(t, "midpoint", at(fed, "policy_rate_pct"), 3.625)
	eq(t, "range", at(fed, "target_range_pct"), []any{3.5, 3.75})
	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"fed","what":"rate"}`, now)
	eq(t, "no key, no range", at(d, "banks", "FED", "target_range_pct"), nil)

	// A sweep: one bank's dead series costs that bank its rate only.
	v.mu.Lock()
	v.bisFail["JP"] = true
	v.mu.Unlock()
	_, d = v.mustFetch(t, "cb_policy_rates", `{"bank":"all"}`, now)
	if n := len(d["banks"].(map[string]any)); n != 9 {
		t.Fatalf("all: %d banks", n)
	}
	eq(t, "boj rate gone", at(d, "banks", "BOJ", "rate_available"), false)
	eq(t, "boj calendar kept", at(d, "banks", "BOJ", "next_decision"), "2026-09-18")
	near(t, "ecb unharmed", at(d, "banks", "ECB", "policy_rate_pct"), 2.25)
}

// TestPublicDataCBPolicyBOC covers the live Bank of Canada Valet source
// (C723): it overrides the BIS series (which lags a fresh decision), falls
// back to BIS on a Valet failure, detects the last change over the recent
// window (or says there was none), and rejects a malformed Valet body.
func TestPublicDataCBPolicyBOC(t *testing.T) {
	now := unix("2026-10-30")

	// Live Valet value wins over BIS (bis_default.csv: 2.25 as of
	// 2026-08-12, no prior row to diff against).
	v := newPDEnv(t, false)
	_, d := v.mustFetch(t, "cb_policy_rates", `{"bank":"BOC","what":"rate"}`, now)
	boc := at(d, "banks", "BOC")
	near(t, "boc rate", at(boc, "policy_rate_pct"), 2.0)
	eq(t, "boc as_of", at(boc, "rate_as_of"), "2026-10-29")
	eq(t, "boc effective", at(boc, "rate_effective_from"), "2026-10-28")
	near(t, "boc previous", at(boc, "previous_rate_pct"), 2.25)
	near(t, "boc bps", at(boc, "last_change_bps"), -25.0)
	eq(t, "boc change note empty", at(boc, "last_change_note"), nil)
	eq(t, "boc available", at(boc, "rate_available"), true)
	if src, _ := at(boc, "rate_source").(string); !strings.Contains(src, "Valet") {
		t.Errorf("boc rate_source %v", src)
	}
	eq(t, "boc not stale", at(boc, "rate_may_be_stale"), false)
	hosts := v.fakes["www.bankofcanada.ca"]
	if hosts.count() != 1 {
		t.Fatalf("boc hits = %d", hosts.count())
	}
	urls, _ := hosts.seen()
	if !strings.Contains(urls[0], "/valet/observations/V39079/json") || !strings.Contains(urls[0], "recent=400") {
		t.Errorf("boc request %s", urls[0])
	}

	// No change in the recent window: previous_rate_pct stays nil and the
	// note says so, but the live value (and its as_of) still wins over BIS.
	v2 := newPDEnv(t, false)
	v2.mu.Lock()
	v2.bocFile = "boc_valet_flat.json"
	v2.mu.Unlock()
	_, d = v2.mustFetch(t, "cb_policy_rates", `{"bank":"BOC","what":"rate"}`, now)
	boc = at(d, "banks", "BOC")
	near(t, "flat rate", at(boc, "policy_rate_pct"), 2.25)
	eq(t, "flat as_of", at(boc, "rate_as_of"), "2026-10-15")
	eq(t, "flat previous nil", at(boc, "previous_rate_pct"), nil)
	if note, _ := at(boc, "last_change_note").(string); !strings.Contains(note, "unchanged") {
		t.Errorf("flat last_change_note %v", note)
	}

	// A malformed Valet body (non-numeric value, missing date, missing
	// value object) leaves no usable observation on this, the first ever
	// request (so there is no stale cached copy to fall back on):
	// parseBOCValet rejects it, and cbRate falls back to whatever BIS
	// already filled.
	v3 := newPDEnv(t, false)
	v3.mu.Lock()
	v3.bocFile = "boc_valet_malformed.json"
	v3.mu.Unlock()
	_, d = v3.mustFetch(t, "cb_policy_rates", `{"bank":"BOC","what":"rate"}`, now)
	boc = at(d, "banks", "BOC")
	near(t, "malformed falls back to BIS", at(boc, "policy_rate_pct"), 2.25)
	eq(t, "malformed as_of is BIS", at(boc, "rate_as_of"), "2026-08-12")
	if src, _ := at(boc, "rate_source").(string); !strings.Contains(src, "BIS") {
		t.Errorf("malformed rate_source %v", src)
	}

	// A Valet fetch failure (e.g. a 500) on the first ever request also
	// falls back to BIS, with BIS's own staleness logic intact (2026-08-12
	// predates the 2026-09-02 and 2026-10-28 scheduled decisions).
	v4 := newPDEnv(t, false)
	v4.mu.Lock()
	v4.bocFail = true
	v4.mu.Unlock()
	_, d = v4.mustFetch(t, "cb_policy_rates", `{"bank":"BOC","what":"rate"}`, now)
	boc = at(d, "banks", "BOC")
	near(t, "fallback rate", at(boc, "policy_rate_pct"), 2.25)
	eq(t, "fallback as_of", at(boc, "rate_as_of"), "2026-08-12")
	if src, _ := at(boc, "rate_source").(string); !strings.Contains(src, "BIS") {
		t.Errorf("fallback rate_source %v", src)
	}
	eq(t, "fallback stale", at(boc, "rate_may_be_stale"), true)
}

// TestPublicDataCBPolicyBOE covers the Bank of England's own Bank Rate page
// (C841): read only when a scheduled decision may be unreflected in BIS
// (bis_GB.csv: 3.75 as of 2026-08-24, before the 2026-09-17 and 2026-11-05
// MPC dates); a newer level overrides BIS, an unchanged one only confirms
// it, and an older page, a malformed page or a failure keeps BIS as is.
func TestPublicDataCBPolicyBOE(t *testing.T) {
	now := unix("2026-11-09")
	withPage := func(file string, fail bool) (*pdEnv, map[string]any) {
		v := newPDEnv(t, false)
		v.mu.Lock()
		v.boeFile, v.boeFail = file, fail
		v.mu.Unlock()
		_, d := v.mustFetch(t, "cb_policy_rates", `{"bank":"BOE","what":"rate"}`, now)
		return v, at(d, "banks", "BOE").(map[string]any)
	}
	keepsBIS := func(name string, boe map[string]any) {
		t.Helper()
		near(t, name+" rate", at(boe, "policy_rate_pct"), 3.75)
		eq(t, name+" as_of", at(boe, "rate_as_of"), "2026-08-24")
		eq(t, name+" effective", at(boe, "rate_effective_from"), "2026-06-03")
		near(t, name+" previous", at(boe, "previous_rate_pct"), 4.0)
		near(t, name+" bps", at(boe, "last_change_bps"), -25.0)
		if src, _ := at(boe, "rate_source").(string); !strings.Contains(src, "BIS") {
			t.Errorf("%s rate_source %v", name, src)
		}
		eq(t, name+" stale", at(boe, "rate_may_be_stale"), true)
		if r, _ := at(boe, "rate_stale_reason").(string); !strings.Contains(r, "2026-11-05") {
			t.Errorf("%s stale reason %v", name, r)
		}
	}

	// A newer level on the official page wins.
	v, boe := withPage("boe_bank_rate.html", false)
	near(t, "raised rate", at(boe, "policy_rate_pct"), 4.0)
	eq(t, "raised as_of", at(boe, "rate_as_of"), "2026-11-05")
	eq(t, "raised effective", at(boe, "rate_effective_from"), "2026-11-05")
	near(t, "raised previous", at(boe, "previous_rate_pct"), 3.75)
	near(t, "raised bps", at(boe, "last_change_bps"), 25.0)
	eq(t, "raised no change note", at(boe, "last_change_note"), nil)
	if src, _ := at(boe, "rate_source").(string); !strings.Contains(src, "https://www.bankofengland.co.uk/monetary-policy/the-interest-rate-bank-rate") {
		t.Errorf("raised rate_source %v", src)
	}
	eq(t, "raised not stale", at(boe, "rate_may_be_stale"), false)
	eq(t, "raised no stale reason", at(boe, "rate_stale_reason"), nil)
	if n := v.fakes["www.bankofengland.co.uk"].count(); n != 1 {
		t.Fatalf("boe hits = %d", n)
	}
	for k := range boe {
		if k == "officialFrom" || k == "official_from" {
			t.Errorf("unexported field leaked as %s", k)
		}
	}

	// An unchanged level dated after BIS confirms it: as_of moves, the
	// last change stays BIS's, and the decision counts as reflected.
	_, boe = withPage("boe_bank_rate_hold.html", false)
	near(t, "hold rate", at(boe, "policy_rate_pct"), 3.75)
	eq(t, "hold as_of", at(boe, "rate_as_of"), "2026-11-05")
	eq(t, "hold effective", at(boe, "rate_effective_from"), "2026-06-03")
	near(t, "hold previous", at(boe, "previous_rate_pct"), 4.0)
	near(t, "hold bps", at(boe, "last_change_bps"), -25.0)
	eq(t, "hold not stale", at(boe, "rate_may_be_stale"), false)

	// A page no newer than BIS, a malformed page and a failed fetch all
	// keep the BIS answer and its staleness.
	_, boe = withPage("boe_bank_rate_old.html", false)
	keepsBIS("old page", boe)
	_, boe = withPage("boe_bank_rate_malformed.html", false)
	keepsBIS("malformed page", boe)
	_, boe = withPage("", true)
	keepsBIS("failed fetch", boe)

	// No scheduled decision after rate_as_of: the page is never read.
	v = newPDEnv(t, false)
	v.mustFetch(t, "cb_policy_rates", `{"bank":"BOE","what":"rate"}`, unix("2026-08-25"))
	if n := v.fakes["www.bankofengland.co.uk"].count(); n != 0 {
		t.Errorf("boe read without a missed decision: %d", n)
	}
}

// TestPublicDataCBPolicyECB covers the ECB's own key interest rates table
// (C845), read like the Bank of England page: only when a scheduled
// decision may be unreflected in BIS (bis_XM.csv: 2.25 as of 2026-08-12,
// before the 2026-09-10 and 2026-10-29 Governing Council dates). The table
// lists changes with their effective dates (the 2026-09-10 hike took effect
// on 2026-09-16); its newest row by date gives the deposit facility rate.
func TestPublicDataCBPolicyECB(t *testing.T) {
	oct, nov := unix("2026-10-01"), unix("2026-11-09")
	withPage := func(file string, fail bool, now int64) (*pdEnv, map[string]any) {
		v := newPDEnv(t, false)
		v.mu.Lock()
		v.ecbFile, v.ecbFail = file, fail
		v.mu.Unlock()
		_, d := v.mustFetch(t, "cb_policy_rates", `{"bank":"ECB","what":"rate"}`, now)
		return v, at(d, "banks", "ECB").(map[string]any)
	}
	keepsBIS := func(name string, ecb map[string]any) {
		t.Helper()
		near(t, name+" rate", at(ecb, "policy_rate_pct"), 2.25)
		eq(t, name+" as_of", at(ecb, "rate_as_of"), "2026-08-12")
		eq(t, name+" effective", at(ecb, "rate_effective_from"), "2026-06-17")
		near(t, name+" previous", at(ecb, "previous_rate_pct"), 2.0)
		near(t, name+" bps", at(ecb, "last_change_bps"), 25.0)
		if src, _ := at(ecb, "rate_source").(string); !strings.Contains(src, "BIS") {
			t.Errorf("%s rate_source %v", name, src)
		}
		eq(t, name+" stale", at(ecb, "rate_may_be_stale"), true)
		if r, _ := at(ecb, "rate_stale_reason").(string); !strings.Contains(r, "2026-09-10") {
			t.Errorf("%s stale reason %v", name, r)
		}
	}
	raised := func(name string, ecb map[string]any) {
		t.Helper()
		near(t, name+" rate", at(ecb, "policy_rate_pct"), 2.5)
		eq(t, name+" as_of", at(ecb, "rate_as_of"), "2026-09-16")
		eq(t, name+" effective", at(ecb, "rate_effective_from"), "2026-09-16")
		near(t, name+" previous", at(ecb, "previous_rate_pct"), 2.25)
		near(t, name+" bps", at(ecb, "last_change_bps"), 25.0)
		eq(t, name+" no change note", at(ecb, "last_change_note"), nil)
		if src, _ := at(ecb, "rate_source").(string); !strings.Contains(src, "https://www.ecb.europa.eu/stats/policy_and_exchange_rates/key_ecb_interest_rates/html/index.en.html") {
			t.Errorf("%s rate_source %v", name, src)
		}
	}

	// A newer level on the official table wins; the decision it reflects
	// is no longer missed.
	v, ecb := withPage("ecb_key_rates.html", false, oct)
	raised("raised", ecb)
	eq(t, "raised not stale", at(ecb, "rate_may_be_stale"), false)
	eq(t, "raised no stale reason", at(ecb, "rate_stale_reason"), nil)
	if n := v.fakes["www.ecb.europa.eu"].count(); n != 1 {
		t.Fatalf("ecb hits = %d", n)
	}
	for k := range ecb {
		if k == "officialFrom" || k == "official_from" {
			t.Errorf("unexported field leaked as %s", k)
		}
	}
	// The newest row is found by date, not position, with the year
	// carried down from an earlier row.
	_, ecb = withPage("ecb_key_rates_unordered.html", false, oct)
	raised("unordered", ecb)
	eq(t, "unordered not stale", at(ecb, "rate_may_be_stale"), false)
	// A later decision the table lists no change for stays possibly
	// unreflected: the table only records changes.
	_, ecb = withPage("ecb_key_rates.html", false, nov)
	raised("later decision", ecb)
	eq(t, "later decision stale", at(ecb, "rate_may_be_stale"), true)
	if r, _ := at(ecb, "rate_stale_reason").(string); !strings.Contains(r, "2026-10-29") || strings.Contains(r, "2026-09-10") {
		t.Errorf("later decision stale reason %v", r)
	}

	// An unchanged level dated after BIS confirms it: as_of moves, the
	// last change stays BIS's, and the decision counts as reflected.
	_, ecb = withPage("ecb_key_rates_hold.html", false, oct)
	near(t, "hold rate", at(ecb, "policy_rate_pct"), 2.25)
	eq(t, "hold as_of", at(ecb, "rate_as_of"), "2026-09-16")
	eq(t, "hold effective", at(ecb, "rate_effective_from"), "2026-06-17")
	near(t, "hold previous", at(ecb, "previous_rate_pct"), 2.0)
	near(t, "hold bps", at(ecb, "last_change_bps"), 25.0)
	eq(t, "hold not stale", at(ecb, "rate_may_be_stale"), false)

	// A table no newer than BIS, a malformed table, a failed fetch and a
	// table dated after today all keep the BIS answer and its staleness.
	_, ecb = withPage("ecb_key_rates_old.html", false, oct)
	keepsBIS("old page", ecb)
	_, ecb = withPage("ecb_key_rates_malformed.html", false, oct)
	keepsBIS("malformed page", ecb)
	_, ecb = withPage("", true, oct)
	keepsBIS("failed fetch", ecb)
	_, ecb = withPage("ecb_key_rates.html", false, unix("2026-09-15"))
	keepsBIS("not yet effective", ecb)

	// No scheduled decision after rate_as_of: the page is never read.
	v = newPDEnv(t, false)
	v.mustFetch(t, "cb_policy_rates", `{"bank":"ECB","what":"rate"}`, unix("2026-08-15"))
	if n := v.fakes["www.ecb.europa.eu"].count(); n != 0 {
		t.Errorf("ecb read without a missed decision: %d", n)
	}
}

// TestPublicDataCBPolicyRBA covers the RBA's own cash rate table (C848),
// read like the ECB table: only when a scheduled decision may be
// unreflected in BIS (bis_AU.csv: 4.35 as of 2026-08-06, before the
// 2026-08-11, 2026-09-29 and 2026-11-03 board dates). The table lists
// holds as well as moves, with the day after each meeting as the effective
// date; its newest row by date gives the cash rate target, and the walk
// back to the previous level gives the last change.
func TestPublicDataCBPolicyRBA(t *testing.T) {
	oct, nov := unix("2026-10-01"), unix("2026-11-09")
	withPage := func(file string, fail bool, now int64) (*pdEnv, map[string]any) {
		v := newPDEnv(t, false)
		v.mu.Lock()
		v.rbaFile, v.rbaFail = file, fail
		v.mu.Unlock()
		_, d := v.mustFetch(t, "cb_policy_rates", `{"bank":"RBA","what":"rate"}`, now)
		return v, at(d, "banks", "RBA").(map[string]any)
	}
	keepsBIS := func(name string, rba map[string]any) {
		t.Helper()
		near(t, name+" rate", at(rba, "policy_rate_pct"), 4.35)
		eq(t, name+" as_of", at(rba, "rate_as_of"), "2026-08-06")
		if src, _ := at(rba, "rate_source").(string); !strings.Contains(src, "BIS") {
			t.Errorf("%s rate_source %v", name, src)
		}
		if note, _ := at(rba, "rate_note").(string); !strings.Contains(note, "BIS series") {
			t.Errorf("%s rate_note %v", name, note)
		}
		eq(t, name+" stale", at(rba, "rate_may_be_stale"), true)
		if r, _ := at(rba, "rate_stale_reason").(string); !strings.Contains(r, "2026-08-11") {
			t.Errorf("%s stale reason %v", name, r)
		}
	}
	raised := func(name string, rba map[string]any) {
		t.Helper()
		near(t, name+" rate", at(rba, "policy_rate_pct"), 4.85)
		eq(t, name+" as_of", at(rba, "rate_as_of"), "2026-11-04")
		eq(t, name+" effective", at(rba, "rate_effective_from"), "2026-11-04")
		near(t, name+" previous", at(rba, "previous_rate_pct"), 4.6)
		near(t, name+" bps", at(rba, "last_change_bps"), 25.0)
		eq(t, name+" no change note", at(rba, "last_change_note"), nil)
		eq(t, name+" not stale", at(rba, "rate_may_be_stale"), false)
		eq(t, name+" no stale reason", at(rba, "rate_stale_reason"), nil)
		if src, _ := at(rba, "rate_source").(string); !strings.Contains(src, "https://www.rba.gov.au/statistics/cash-rate/") {
			t.Errorf("%s rate_source %v", name, src)
		}
		if note, _ := at(rba, "rate_note").(string); !strings.Contains(note, "RBA's own cash rate target") {
			t.Errorf("%s rate_note %v", name, note)
		}
	}

	// A newer level on the official table wins, with the last move taken
	// from the table (BIS missed two hikes); the decisions it reflects are
	// no longer missed. Commented-out markup and 1990s rows (no documents
	// cell) are read without error.
	v, rba := withPage("rba_cash_rate.html", false, nov)
	raised("raised", rba)
	if n := v.fakes["www.rba.gov.au"].count(); n != 1 {
		t.Fatalf("rba hits = %d", n)
	}
	// The newest row is found by date, not position.
	_, rba = withPage("rba_cash_rate_unordered.html", false, nov)
	raised("unordered", rba)

	// A hold after a move BIS missed keeps the move's date and size: the
	// level took effect on 2026-09-30, the hold only moves as_of.
	_, rba = withPage("rba_cash_rate_hold.html", false, nov)
	near(t, "hold rate", at(rba, "policy_rate_pct"), 4.6)
	eq(t, "hold as_of", at(rba, "rate_as_of"), "2026-11-04")
	eq(t, "hold effective", at(rba, "rate_effective_from"), "2026-09-30")
	near(t, "hold previous", at(rba, "previous_rate_pct"), 4.35)
	near(t, "hold bps", at(rba, "last_change_bps"), 25.0)
	eq(t, "hold not stale", at(rba, "rate_may_be_stale"), false)

	// A table no newer than BIS, a malformed newest target, a failed fetch
	// and a table dated after today all keep the BIS answer and its
	// staleness.
	_, rba = withPage("rba_cash_rate_old.html", false, oct)
	keepsBIS("old page", rba)
	_, rba = withPage("rba_cash_rate_malformed.html", false, nov)
	keepsBIS("malformed page", rba)
	_, rba = withPage("", true, nov)
	keepsBIS("failed fetch", rba)
	_, rba = withPage("rba_cash_rate.html", false, oct)
	keepsBIS("not yet effective", rba)

	// No scheduled decision after rate_as_of: the page is never read.
	v = newPDEnv(t, false)
	v.mustFetch(t, "cb_policy_rates", `{"bank":"RBA","what":"rate"}`, unix("2026-08-08"))
	if n := v.fakes["www.rba.gov.au"].count(); n != 0 {
		t.Errorf("rba read without a missed decision: %d", n)
	}
}

// TestPublicDataCBBOI pins the Bank of Israel's GetInterest (C995): its
// future nextInterestDate becomes next_decision; a past date, a failed or
// malformed read keep the unknown schedule; its rate wins over a different
// or older BIS value without an invented change date.
func TestPublicDataCBBOI(t *testing.T) {
	nov := unix("2026-11-15")
	get := func(file string, fail bool, what string) (*pdEnv, map[string]any) {
		t.Helper()
		v := newPDEnv(t, false)
		v.boiFile, v.boiFail = file, fail
		_, d := v.mustFetch(t, "cb_policy_rates", `{"bank":"Bank of Israel","what":"`+what+`"}`, nov)
		return v, at(d, "banks", "BOI").(map[string]any)
	}
	unknown := func(name string, boi map[string]any) {
		t.Helper()
		eq(t, name+" status", at(boi, "schedule_status"), "unknown")
		eq(t, name+" next", at(boi, "next_decision"), nil)
		if note, _ := at(boi, "calendar_note").(string); !strings.Contains(note, "could not be read") {
			t.Errorf("%s calendar_note %v", name, note)
		}
	}
	keepsBIS := func(name string, boi map[string]any) {
		t.Helper()
		near(t, name+" rate", at(boi, "policy_rate_pct"), 2.25)
		eq(t, name+" as_of", at(boi, "rate_as_of"), "2026-08-12")
		eq(t, name+" source", at(boi, "rate_source"), "BIS daily central bank policy rates (stats.bis.org, WS_CBPOL)")
		eq(t, name+" stale", at(boi, "rate_may_be_stale"), true)
	}
	official := func(name string, boi map[string]any, rate float64) {
		t.Helper()
		near(t, name+" rate", at(boi, "policy_rate_pct"), rate)
		eq(t, name+" as_of", at(boi, "rate_as_of"), "2026-11-01")
		eq(t, name+" not stale", at(boi, "rate_may_be_stale"), false)
		if src, _ := at(boi, "rate_source").(string); !strings.Contains(src, "https://www.boi.org.il/PublicApi/GetInterest") {
			t.Errorf("%s rate_source %v", name, src)
		}
	}

	// A future date is the next decision; a different level wins with no
	// change date or size.
	v, boi := get("boi_interest.json", false, "both")
	eq(t, "status", at(boi, "schedule_status"), "scheduled")
	eq(t, "next", at(boi, "next_decision"), "2026-11-23")
	eq(t, "upcoming", at(boi, "upcoming_decisions"), []any{"2026-11-23"})
	if src, _ := at(boi, "calendar_source").(string); !strings.Contains(src, "GetInterest nextInterestDate") {
		t.Errorf("calendar_source %v", src)
	}
	eq(t, "no note", at(boi, "calendar_note"), nil)
	official("changed", boi, 3.25)
	eq(t, "no effective", at(boi, "rate_effective_from"), nil)
	eq(t, "no previous", at(boi, "previous_rate_pct"), nil)
	eq(t, "no bps", at(boi, "last_change_bps"), nil)
	if note, _ := at(boi, "last_change_note").(string); !strings.Contains(note, "2.25% as of 2026-08-12") || !strings.Contains(note, "no change date") {
		t.Errorf("last_change_note %v", note)
	}
	if n := v.fakes["www.boi.org.il"].count(); n != 1 {
		t.Errorf("boi hits = %d, want one read for rate and schedule", n)
	}

	// next_meeting reads it too (the static table has no date left).
	_, boi = get("boi_interest.json", false, "next_meeting")
	eq(t, "next_meeting next", at(boi, "next_decision"), "2026-11-23")
	eq(t, "next_meeting no rate", at(boi, "policy_rate_pct"), nil)

	// The same level, published after BIS, only moves rate_as_of forward.
	_, boi = get("boi_interest_same.json", false, "both")
	official("same", boi, 2.25)
	if note, _ := at(boi, "last_change_note").(string); !strings.Contains(note, "unchanged across") {
		t.Errorf("same last_change_note %v", note)
	}

	// A past date keeps the schedule unknown (the rate still updates).
	_, boi = get("boi_interest_past.json", false, "both")
	unknown("past", boi)
	official("past", boi, 3.25)

	// A failed or malformed read keeps BIS and the unknown schedule.
	_, boi = get("", true, "both")
	unknown("failed", boi)
	keepsBIS("failed", boi)
	_, boi = get("boi_interest_malformed.json", false, "both")
	unknown("malformed", boi)
	keepsBIS("malformed", boi)
}

// cbCalendarHorizonDays is how far ahead every listed bank must have a
// scheduled decision: the next one at a fixed date, and the table's last
// one against the real clock (so the lists are refreshed before they run
// out).
const cbCalendarHorizonDays = 60

// TestPublicDataCBCalendarCoverage pins the decision calendars at a fixed
// date: each bank either has a next decision within the horizon or says
// explicitly (schedule_status "unknown", with a reason) that it has none.
func TestPublicDataCBCalendarCoverage(t *testing.T) {
	v := newPDEnv(t, false)
	ref := "2026-10-15"
	limit := mustDay(t, ref).AddDate(0, 0, cbCalendarHorizonDays).Format("2006-01-02")
	_, d := v.mustFetch(t, "cb_policy_rates", `{"bank":"all","what":"next_meeting"}`, unix(ref))
	for _, b := range services.CBCalendarsForTest() {
		row := at(d, "banks", b.Code)
		// A bank with a live next date (BOI) is scheduled when it reads,
		// and otherwise unknown with its reason.
		if b.ScheduleUnknown != "" && at(row, "schedule_status") != "scheduled" {
			eq(t, b.Code+" status", at(row, "schedule_status"), "unknown")
			eq(t, b.Code+" note", at(row, "calendar_note"), b.ScheduleUnknown)
			eq(t, b.Code+" no next", at(row, "next_decision"), nil)
			continue
		}
		eq(t, b.Code+" status", at(row, "schedule_status"), "scheduled")
		next, _ := at(row, "next_decision").(string)
		if next == "" || next > limit {
			t.Errorf("%s: next decision %q is not within %d days of %s; add the bank's newly published dates", b.Code, next, cbCalendarHorizonDays, ref)
		}
	}
	// Every listed date is a real calendar day, in order.
	for _, b := range services.CBCalendarsForTest() {
		for i, ds := range b.Decisions {
			mustDay(t, ds)
			if i > 0 && ds <= b.Decisions[i-1] {
				t.Errorf("%s: decisions out of order at %s", b.Code, ds)
			}
		}
	}
}

// TestPublicDataCBCalendarFreshness runs against the real clock: it fails
// when a bank's last listed decision is fewer than the horizon away, so the
// table is refreshed from the bank's published calendar before it runs dry.
// A bank with an explicitly unknown schedule only logs a reminder.
func TestPublicDataCBCalendarFreshness(t *testing.T) {
	limit := time.Now().UTC().AddDate(0, 0, cbCalendarHorizonDays).Format("2006-01-02")
	for _, b := range services.CBCalendarsForTest() {
		last := b.Decisions[len(b.Decisions)-1]
		switch {
		case b.ScheduleUnknown != "":
			t.Logf("%s: schedule unknown (%s); add its published dates when available", b.Code, b.ScheduleUnknown)
		case last < limit:
			t.Errorf("%s: last listed decision %s is fewer than %d days away; refresh it from %s", b.Code, last, cbCalendarHorizonDays, b.CalendarSource)
		}
	}
}

func mustDay(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		t.Fatalf("bad date %q: %v", s, err)
	}
	return d
}

func TestPublicDataNowcasts(t *testing.T) {
	now := unix("2026-09-26")
	v := newPDEnv(t, true)
	_, d := v.mustFetch(t, "us_nowcasts", `{"measure":"gdp"}`, now)
	g := at(d, "nowcasts", 0)
	eq(t, "name", at(g, "name"), "Atlanta Fed GDPNow")
	eq(t, "quarter", at(g, "target_period"), "2026:Q3")
	near(t, "value", at(g, "latest_value"), 5.0)
	eq(t, "as_of", at(g, "latest_as_of"), "2026-09-25")
	eq(t, "next", at(g, "next_update"), "2026-09-30")
	near(t, "unrounded", at(g, "latest_value_unrounded"), 5.0163)
	near(t, "previous", at(g, "previous_value"), 5.0796)
	eq(t, "previous as_of", at(g, "previous_as_of"), "2026-09-17")
	urls, _ := v.fakes["api.stlouisfed.org"].seen()
	if !strings.Contains(urls[0], "realtime_end=9999-12-31") || !strings.Contains(urls[0], "series_id=GDPNOW") {
		t.Errorf("vintages request %s", urls[0])
	}
	var q3, q4 map[string]any
	for _, n := range d["nowcasts"].([]any) {
		m := n.(map[string]any)
		if m["name"] == "NY Fed Staff Nowcast" && m["target_period"] == "2026:Q3" {
			q3 = m
		}
		if m["name"] == "NY Fed Staff Nowcast" && m["target_period"] == "2026:Q4" {
			q4 = m
		}
	}
	if q3 == nil || q4 == nil {
		t.Fatalf("NY Fed open quarters: %v", d["nowcasts"])
	}
	near(t, "q3", q3["latest_value"], 2.331)
	eq(t, "q3 as_of", q3["latest_as_of"], "2026-09-25")
	near(t, "q3 previous", q3["previous_value"], 2.331)
	eq(t, "q3 previous as_of", q3["previous_as_of"], "2026-09-18")
	eq(t, "q3 next", q3["next_update"], "2026-10-02")
	eq(t, "q3 50%", at(q3, "bands_pct", "50%"), []any{1.18, 3.46})
	eq(t, "q3 80%", at(q3, "bands_pct", "80%"), []any{0.11, 4.57})
	if !strings.Contains(q3["source_statement"].(string), "2026:Q3 is 2.3%") {
		t.Errorf("statement %v", q3["source_statement"])
	}
	near(t, "q4", q4["latest_value"], 2.592)
	// C1413: source_url is one URL an agent can fetch; the data files are
	// listed apart.
	eq(t, "q3 source_url", q3["source_url"], "https://www.newyorkfed.org/research/policy/nowcast")
	eq(t, "q3 data_urls", q3["data_urls"], []any{"https://www.newyorkfed.org/medialibrary/Research/Interactives/Data/NowCast/data/2026Q3.csv"})
	eq(t, "gdpnow has no data_urls", at(g, "data_urls"), nil)
	if len(d["nowcasts"].([]any)) != 3 {
		t.Errorf("Q2 (advance print out) is not a nowcast: %v", d["nowcasts"])
	}

	_, d = v.mustFetch(t, "us_nowcasts", `{"measure":"CPI"}`, now)
	eq(t, "measure", d["measure"], "inflation")
	var sep, aug map[string]any
	for _, n := range d["nowcasts"].([]any) {
		m := n.(map[string]any)
		switch m["target_period"] {
		case "2026-09":
			sep = m
		case "2026-08":
			aug = m
		}
	}
	cpi := at(sep, "series", "CPI")
	near(t, "mom", at(cpi, "mom_nowcast"), 0.5)
	near(t, "yoy", at(cpi, "yoy_nowcast"), 3.569)
	eq(t, "mom as_of", at(cpi, "mom_as_of"), "2026-09-25")
	near(t, "mom previous", at(cpi, "mom_previous"), 0.435)
	eq(t, "mom previous as_of", at(cpi, "mom_previous_as_of"), "2026-09-22")
	eq(t, "unchanged since", at(cpi, "mom_unchanged_since"), "2026-09-23")
	near(t, "aug actual", at(aug, "series", "CPI", "mom_actual"), 0.396)
	eq(t, "aug actual date", at(aug, "series", "CPI", "mom_actual_date"), "2026-09-11")
	if at(aug, "series", "PCE", "yoy_actual") != nil {
		t.Error("PCE's print is not out yet")
	}
	// C1423: the row fields carry the headline, CPI year over year.
	near(t, "cleveland latest_value", sep["latest_value"], 3.569)
	if sep["previous_value"] == nil || sep["previous_value"] != at(cpi, "yoy_previous") || sep["previous_as_of"] != at(cpi, "yoy_previous_as_of") {
		t.Errorf("cleveland previous: %v %v, CPI %v", sep["previous_value"], sep["previous_as_of"], cpi)
	}
	eq(t, "cleveland source_url", sep["source_url"], "https://www.clevelandfed.org/indicators-and-data/inflation-nowcasting")
	eq(t, "cleveland data_urls", sep["data_urls"], []any{
		"https://www.clevelandfed.org/-/media/files/webcharts/inflationnowcasting/nowcast_month.json",
		"https://www.clevelandfed.org/-/media/files/webcharts/inflationnowcasting/nowcast_year.json"})
	for _, n := range d["nowcasts"].([]any) {
		if u, _ := n.(map[string]any)["source_url"].(string); strings.ContainsAny(u, " ;(") {
			t.Errorf("source_url must be one URL: %q", u)
		}
	}

	// Without the FRED key the previous GDPNow value is null, and says why.
	k := newPDEnv(t, false)
	_, d = k.mustFetch(t, "us_nowcasts", `{"measure":"gdp"}`, now)
	g = at(d, "nowcasts", 0)
	if at(g, "previous_value") != nil || !strings.Contains(at(g, "previous_note").(string), "FRED key") || k.fakes["api.stlouisfed.org"].count() != 0 {
		t.Errorf("no key: %v", g)
	}
	// A source that stops answering is served from its last copy, flagged.
	k.fakes["www.newyorkfed.org"].set("500")
	item, d := k.mustFetch(t, "us_nowcasts", `{"measure":"gdp"}`, unix("2026-09-28"))
	eq(t, "stale kept", len(d["nowcasts"].([]any)), 3)
	eq(t, "flagged", item["stale"], true)
	// One source down with no copy degrades that source only.
	k2 := newPDEnv(t, false)
	k2.fakes["www.newyorkfed.org"].set("500")
	_, d = k2.mustFetch(t, "us_nowcasts", `{"measure":"gdp"}`, now)
	eq(t, "only gdpnow", len(d["nowcasts"].([]any)), 1)
	eq(t, "error named", at(d, "source_errors", 0, "source"), "NY Fed Staff Nowcast")
	eq(t, "partial", d["partial"], true)
	if _, d = k.mustFetch(t, "us_nowcasts", `{"measure":"inflation"}`, now); d["partial"] != nil {
		t.Errorf("every source answered: no partial: %v", d["partial"])
	}
}

// --- the framework ---------------------------------------------------------------

func TestPublicDataArenaLeaderboard(t *testing.T) {
	v := newPDEnv(t, false)
	now := unix("2026-10-24")
	item, d := v.mustFetch(t, "ai_model_leaderboard", `{}`, now)
	eq(t, "board", d["board"], "text")
	eq(t, "subset", d["subset"], "text_style_control")
	eq(t, "category", d["category"], "overall")
	eq(t, "count", d["count"], 25.0)
	eq(t, "total", d["total_models_on_board"], 418.0)
	eq(t, "matched", d["matched_entries"], 418.0)
	m0 := at(d, "models", 0)
	eq(t, "rank 1", at(m0, "rank"), 1.0)
	eq(t, "model", at(m0, "model"), "Gemini 4 Argon (High)")
	eq(t, "org", at(m0, "org"), "google")
	eq(t, "license", at(m0, "license"), "Proprietary")
	near(t, "score", at(m0, "score"), 1517.2)
	eq(t, "ci", at(m0, "ci"), []any{1510.6, 1523.8})
	eq(t, "votes", at(m0, "votes"), 10083.0)
	eq(t, "rank order", at(d, "models", 24, "rank"), 25.0)
	eq(t, "as_of", item["as_of"], "2026-10-22")
	eq(t, "publish date", d["leaderboard_publish_date"], "2026-10-22")
	eq(t, "freshness", item["freshness"] != nil, true)
	eq(t, "untrusted", item["text_is_untrusted"], true)
	eq(t, "licence", item["licence"], "CC BY 4.0")
	urls, _ := v.fakes["datasets-server.huggingface.co"].seen()
	if len(urls) != 1 || !strings.Contains(urls[0], "config=text_style_control") || !strings.Contains(urls[0], "orderby=%22rank%22") ||
		!strings.Contains(urls[0], "where=%22category%22%3D%27overall%27") {
		t.Errorf("request %v", urls)
	}
	if !strings.HasPrefix(item["source_url"].(string), "https://datasets-server.huggingface.co/filter?") {
		t.Errorf("source_url %v", item["source_url"])
	}

	// A model filter searches the whole board: rank 18 is beyond the head.
	_, d = v.mustFetch(t, "ai_model_leaderboard", `{"model":"Kimi","limit":3}`, now)
	eq(t, "matched", d["matched_entries"], 7.0)
	eq(t, "total still the board", d["total_models_on_board"], 418.0)
	eq(t, "count", d["count"], 3.0)
	eq(t, "kimi rank", at(d, "models", 0, "rank"), 18.0)
	eq(t, "kimi", at(d, "models", 0, "model"), "Kimi K3 (Max)")
	_, d = v.mustFetch(t, "ai_model_leaderboard", `{"organization":"moonshot","board":"Chat"}`, now)
	eq(t, "alias", d["board"], "text")
	eq(t, "org rows", d["count"], 7.0)
	urls, _ = v.fakes["datasets-server.huggingface.co"].seen()
	if !strings.Contains(urls[len(urls)-1], "%22organization%22+ILIKE+%27%25moonshot%25%27") {
		t.Errorf("org request %s", urls[len(urls)-1])
	}
	_, d = v.mustFetch(t, "ai_model_leaderboard", `{"model":"nosuchmodel"}`, now)
	eq(t, "none", d["count"], 0.0)
	eq(t, "none models", d["models"], []any{})
	if !strings.Contains(d["note"].(string), "not be rated yet") {
		t.Errorf("no-match note %v", d["note"])
	}
	// The board page is cached: four calls, one board fetch and three filters.
	if n := v.fakes["datasets-server.huggingface.co"].count(); n != 4 {
		t.Errorf("%d upstream requests, want 4", n)
	}
	// The viewer sometimes answers an error with HTTP 200: that is a failure
	// (refunded), never an empty board.
	if _, err := v.fetch(t, "ai_model_leaderboard", `{"model":"flaky"}`, now); code(err) != "upstream_failed" {
		t.Errorf("an error body with 200: %v", err)
	}
	// Arena's search, document, image and video boards each read their own subset.
	for board, subset := range map[string]string{"search": "search_style_control", "document": "document_style_control",
		"text_to_image": "text_to_image", "image_edit": "image_edit", "text_to_video": "text_to_video", "Video": "text_to_video"} {
		_, d = v.mustFetch(t, "ai_model_leaderboard", `{"board":"`+board+`"}`, now)
		eq(t, board+" subset", d["subset"], subset)
		eq(t, board+" category", d["category"], "overall")
		urls, _ = v.fakes["datasets-server.huggingface.co"].seen()
		found := false
		for _, u := range urls {
			found = found || strings.Contains(u, "config="+subset+"&")
		}
		if !found {
			t.Errorf("%s: no request for config=%s in %v", board, subset, urls)
		}
	}
}

func TestPublicDataParamValidation(t *testing.T) {
	now := unix("2026-09-29")
	bad := []string{
		`{}`,
		`{"dataset":"nope"}`,
		`{"dataset":"sea_ice_extent","params":[]}`,
		`{"dataset":"sea_ice_extent","params":{"date":"2026-7-1"}}`,
		`{"dataset":"sea_ice_extent","params":{"date":"2026-02-30"}}`,
		`{"dataset":"sea_ice_extent","params":{"date":20260701}}`,
		`{"dataset":"sea_ice_extent","params":{"start_date":"2026-07-02","end_date":"2026-07-01"}}`,
		`{"dataset":"sea_ice_extent","params":{"limit":0}}`,
		// C1416: a day after today or before the file starts is refused, uncharged.
		`{"dataset":"sea_ice_extent","params":{"date":"2026-09-30"}}`,
		`{"dataset":"sea_ice_extent","params":{"date":"1978-10-25"}}`,
		`{"dataset":"sea_ice_extent","params":{"start_date":"2026-10-01"}}`,
		`{"dataset":"sea_ice_extent","params":{"end_date":"1970-12-31"}}`,
		`{"dataset":"sea_ice_extent","params":{"limit":1201}}`,
		`{"dataset":"sea_ice_extent","params":{"limit":"5.0"}}`, // quoted digits are taken (a /call/ query field); anything else quoted is not
		`{"dataset":"sea_ice_extent","params":{"limit":1.5}}`,
		`{"dataset":"sea_ice_extent","params":{"url":"https://evil.example/"}}`,
		`{"dataset":"sea_ice_extent","params":{"date":"2026-07-01","date":"2026-07-02"}}`,
		`{"dataset":"sea_ice_extent","extra":1}`,
		`{"dataset":"noaa_station_daily","params":{}}`,
		`{"dataset":"noaa_station_daily","params":{"station":"../etc"}}`,
		`{"dataset":"noaa_station_daily","params":{"station":"USW0001475"}}`,
		`{"dataset":"noaa_station_daily","params":{"station":"KMWN","start_date":"2024-01-01","end_date":"2026-01-01"}}`,
		`{"dataset":"noaa_station_daily","params":{"station":"KMWN","elements":"WSFG,EVIL"}}`,
		`{"dataset":"noaa_station_daily","params":{"station":"KMWN","elements":"WSFG,WSFG"}}`,
		`{"dataset":"food_recalls","params":{"firm":"a\"b"}}`,
		`{"dataset":"food_recalls","params":{"firm":"   "}}`,
		`{"dataset":"food_recalls","params":{"firm":"x\u0000y"}}`,
		`{"dataset":"food_recalls","params":{"firm":"Synear","status":"maybe"}}`,
		`{"dataset":"congress_bills","params":{"query":"x","congress":0}}`,
		`{"dataset":"fec_candidate_totals","params":{}}`,
		`{"dataset":"fec_candidate_totals","params":{"candidate":"A B","candidate_id":"H2TX30123"}}`,
		`{"dataset":"fec_candidate_totals","params":{"candidate_id":"../x"}}`,
		`{"dataset":"fec_candidate_totals","params":{"candidate":"Crockett","cycle":2025}}`,
		`{"dataset":"crypto_spot_price","params":{"coin_id":"bit coin"}}`,
		`{"dataset":"crypto_spot_price","params":{"coin_id":"bitcoin","vs_currency":"u"}}`,
		`{"dataset":"crypto_spot_price","params":{"coin_id":"bitcoin","vs_currency":"zzz"}}`,
		`{"dataset":"fred_series","params":{"series_id":"SP500"}}`,
		`{"dataset":"fred_series","params":{"series_id":"GDPC1","units":"sqrt"}}`,
		`{"dataset":"cb_policy_rates","params":{"bank":"Central Bank of Narnia"}}`,
		`{"dataset":"cb_policy_rates","params":{"bank":"ECB","what":"market_pricing"}}`,
		`{"dataset":"us_nowcasts","params":{"measure":"vibes"}}`,
		`{"dataset":"ai_model_leaderboard","params":{"board":"music"}}`,
		`{"dataset":"ai_model_leaderboard","params":{"model":"x' OR 1=1 --"}}`,
		`{"dataset":"ai_model_leaderboard","params":{"model":"100%"}}`,
		`{"dataset":"ai_model_leaderboard","params":{"organization":"open_ai"}}`,
		`{"dataset":"ai_model_leaderboard","params":{"limit":101}}`,
	}
	for _, b := range bad {
		if _, _, err := services.PublicDataParseForTest("fetch", json.RawMessage(b), now); code(err) != "invalid_service_data" {
			t.Errorf("%s: %v", b, err)
		}
	}
	// C764: a well-formed value a dataset does not take names that argument
	// and its rule, never the date-range fallback.
	for _, c := range []struct{ args, param, rule string }{
		{`{"dataset":"cb_policy_rates","params":{"bank":"XXX"}}`, "params.bank", "FED, ECB"},
		{`{"dataset":"noaa_station_daily","params":{"station":"KMWN","elements":"XXXX"}}`, "params.elements", "comma-separated subset of WSFG"},
		{`{"dataset":"noaa_station_daily","params":{"station":"KMWN","elements":"WSFG,WSFG"}}`, "params.elements", "each at most once"},
		{`{"dataset":"noaa_station_daily","params":{"station":"ZZZ9"}}`, "params.station", "GHCN id"},
		{`{"dataset":"fred_series","params":{"series_id":"SP500"}}`, "params.series_id", "allowlisted"},
	} {
		_, _, err := services.PublicDataParseForTest("fetch", json.RawMessage(c.args), now)
		msg := pdRefusal(err)
		if !strings.Contains(msg, c.param) || !strings.Contains(msg, c.rule) ||
			strings.Contains(msg, "date range") || strings.Contains(msg, "XXX") || strings.Contains(msg, "ZZZ9") {
			t.Errorf("%s: %v, want %s and its rule", c.args, err, c.param)
		}
	}
	// A real cross-parameter fault keeps the combination refusal.
	if _, _, err := services.PublicDataParseForTest("fetch", json.RawMessage(`{"dataset":"sea_ice_extent","params":{"start_date":"2026-07-02","end_date":"2026-07-01"}}`), now); !strings.Contains(pdRefusal(err), "do not fit together") {
		t.Errorf("reversed window: %v", err)
	}
	for _, b := range []string{`{"requests":[]}`, `{"requests":[` + strings.Repeat(`{"dataset":"sea_ice_extent"},`, 10) + `{"dataset":"sea_ice_extent"}]}`} {
		if _, _, err := services.PublicDataParseForTest("bulk", json.RawMessage(b), now); code(err) != "invalid_service_data" {
			t.Errorf("bulk %s: %v", b[:20], err)
		}
	}
	ids, params, err := services.PublicDataParseForTest("fetch", json.RawMessage(`{"dataset":"cb_policy_rates","params":{"bank":" Copom ","what":"next-meeting"}}`), now)
	if err != nil || ids[0] != "cb_policy_rates" || params[0]["what"] != "next_meeting" || params[0]["bank"] != "Copom" {
		t.Errorf("normalised: %v %v %v", ids, params, err)
	}
	_, params, _ = services.PublicDataParseForTest("fetch", json.RawMessage(`{"dataset":"congress_bills","params":{"query":"shutdown"}}`), unix("2027-01-04"))
	if params[0]["congress"] != int64(120) {
		t.Errorf("current congress: %v", params[0])
	}
	// Nothing invalid is reserved or sent.
	v := newPDEnv(t, true)
	if _, _, err := v.call(t, "fetch", `{"dataset":"fred_series","params":{"series_id":"SP500"}}`, now); code(err) != "invalid_service_data" {
		t.Fatal(err)
	}
	entries, _ := v.meter.Entries(context.Background(), v.db)
	if len(entries) != 0 || v.fakes["api.stlouisfed.org"].count() != 0 {
		t.Errorf("a refused call reserves and sends nothing: %v", entries)
	}
}

func TestPublicDataHostAllowlist(t *testing.T) {
	v := newPDEnv(t, false)
	now := unix("2026-07-12")
	// A host outside the dataset's catalogue entry is refused before any
	// request; so is any catalogue host the dataset does not list.
	for _, host := range []string{"evil.example", "api.coingecko.com"} {
		err := services.PublicDataFetchForTest(v.cfg, v.db, "sea_ice_extent", host, "/x", now)
		if err == nil || !strings.Contains(err.Error(), "host_not_in_catalogue") {
			t.Errorf("%s: %v", host, err)
		}
	}
	if v.fakes["api.coingecko.com"].count() != 0 {
		t.Error("a host the dataset does not list must not be reached")
	}
	// A redirect is never followed, even to another catalogue host.
	trap := v.fakes["api.coingecko.com"]
	nsidc := v.fakes["noaadata.apps.nsidc.org"]
	nsidc.mu.Lock()
	nsidc.redirect = trap.srv.URL + "/api/v3/simple/price"
	nsidc.mu.Unlock()
	nsidc.set("redirect")
	item, err := v.fetch(t, "sea_ice_extent", `{}`, now)
	if code(err) != "upstream_failed" || trap.count() != 0 {
		t.Fatalf("redirect: %v %v, trap hits %d", item, err, trap.count())
	}
	// Through the production safe dialer, loopback is refused at connect.
	safe := services.PublicDataConfigForTest(v.keyDir, map[string]string{"noaadata.apps.nsidc.org": strings.TrimPrefix(nsidc.srv.URL, "http://")}, true)
	nsidc.set("")
	hits := nsidc.count()
	err = services.PublicDataFetchForTest(safe, v.db, "sea_ice_extent", "noaadata.apps.nsidc.org", "/NOAA/G02135/north/daily/data/N_seaice_extent_daily_v4.0.csv", now)
	if err == nil || !strings.Contains(err.Error(), "upstream_busy") || nsidc.count() != hits {
		t.Errorf("safe dialer must refuse loopback: %v", err)
	}
	// An oversized or malformed body fails cleanly.
	nsidc.set("garbage")
	if _, err = v.fetch(t, "sea_ice_extent", `{}`, now+86400*365); code(err) != "upstream_failed" {
		t.Errorf("garbage: %v", err)
	}
}

func TestPublicDataCacheAndStale(t *testing.T) {
	v := newPDEnv(t, false)
	f := v.fakes["noaadata.apps.nsidc.org"]
	t0 := unix("2026-07-12")
	item, _ := v.mustFetch(t, "sea_ice_extent", `{}`, t0)
	eq(t, "first", item["cache"], "miss")
	eq(t, "fetched", item["fetched_at"], time.Unix(t0, 0).UTC().Format(time.RFC3339))
	eq(t, "expires", item["expires_at"], time.Unix(t0+12*3600, 0).UTC().Format(time.RFC3339))
	item, _ = v.mustFetch(t, "sea_ice_extent", `{"date":"2026-07-09"}`, t0+60)
	eq(t, "hit", item["cache"], "hit")
	eq(t, "stale", item["stale"], false)
	if f.count() != 1 {
		t.Fatalf("a fresh copy is served from the cache: %d fetches", f.count())
	}
	// A restart keeps the cache (it is in the database).
	v.build(t)
	item, _ = v.mustFetch(t, "sea_ice_extent", `{}`, t0+120)
	eq(t, "hit after restart", item["cache"], "hit")
	// Past the TTL it is fetched again.
	item, _ = v.mustFetch(t, "sea_ice_extent", `{}`, t0+13*3600)
	eq(t, "expired", item["cache"], "miss")
	if f.count() != 2 {
		t.Fatalf("expired copy refetched: %d", f.count())
	}
	// Upstream down past the TTL: the old copy, flagged stale, never silently.
	f.set("500")
	t1 := t0 + 26*3600
	item, d := v.mustFetch(t, "sea_ice_extent", `{}`, t1)
	eq(t, "stale", item["stale"], true)
	eq(t, "stale cache", item["cache"], "stale")
	eq(t, "still data", d["date"], "2026-07-10")
	eq(t, "fetched_at is the old fetch", item["fetched_at"], time.Unix(t0+13*3600, 0).UTC().Format(time.RFC3339))
	if !strings.Contains(at(item, "sources", 0, "stale_reason").(string), "http_500") {
		t.Errorf("stale reason: %v", item["sources"])
	}
	// Too old to serve even stale: a refusal, refunded.
	_, key, err := v.call(t, "fetch", `{"dataset":"sea_ice_extent"}`, t0+31*86400)
	if code(err) != "upstream_busy" {
		t.Fatalf("beyond the stale window: %v", err)
	}
	if h := pdHold(t, v, key); h.State != "refunded" {
		t.Errorf("refunded: %+v", h)
	}
}

func pdHold(t *testing.T, v *pdEnv, key string) servicestest.Entry {
	t.Helper()
	entries, err := v.meter.Entries(context.Background(), v.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind == "hold" && e.RequestKey == key {
			return e
		}
	}
	t.Fatalf("no hold for %s", key)
	return servicestest.Entry{}
}

func TestPublicDataRateLimitsFollowBand(t *testing.T) {
	now := unix("2026-07-12") - unix("2026-07-12")%60 // the start of a minute
	bulk := `{"requests":[` + strings.TrimSuffix(strings.Repeat(`{"dataset":"sea_ice_extent"},`, 10), ",") + `]}`
	v := newPDEnv(t, false)
	for i := 0; i < 3; i++ {
		if _, _, err := v.call(t, "bulk", bulk, now+int64(i)); err != nil {
			t.Fatalf("bulk %d: %v", i, err)
		}
	}
	before, _ := v.meter.Entries(context.Background(), v.db)
	_, _, err := v.call(t, "fetch", `{"dataset":"sea_ice_extent"}`, now+5)
	var ae *allowance.Err
	if code(err) != "request_rate" || !errorsAs(err, &ae) || ae.RetryAfter != 55 || ae.NextOpenAt != now+60 {
		t.Fatalf("a signed caller gets 30 requests a minute: %v", err)
	}
	after, _ := v.meter.Entries(context.Background(), v.db)
	if len(after) != len(before) {
		t.Error("a rate-limited call reserves nothing")
	}
	if _, _, err = v.call(t, "fetch", `{"dataset":"sea_ice_extent"}`, now+60); err != nil {
		t.Fatalf("the next minute: %v", err)
	}
	// A trusted caller is not held to the signed band's limit.
	v.cls = bandClassifier{allowance.BandTrusted}
	v.build(t)
	for i := 0; i < 5; i++ {
		if _, _, err := v.call(t, "bulk", bulk, now+120+int64(i)); err != nil {
			t.Fatalf("trusted bulk %d: %v", i, err)
		}
	}
}

func errorsAs(err error, target **allowance.Err) bool {
	e, ok := err.(*allowance.Err)
	if ok {
		*target = e
	}
	return ok
}

func TestPublicDataBulkAndPricing(t *testing.T) {
	v := newPDEnv(t, false)
	now := unix("2026-07-12")
	res, key, err := v.call(t, "bulk", `{"requests":[{"dataset":"sea_ice_extent"},{"dataset":"crypto_spot_price","params":{"coin_id":"bitcoin"}},{"dataset":"fred_series","params":{"series_id":"GDPC1"}}]}`, now)
	if err != nil {
		t.Fatal(err)
	}
	results := at(res, "result", "results").([]any)
	eq(t, "items", len(results), 3)
	eq(t, "ok", at(results[0], "error"), nil)
	eq(t, "unavailable without its key", at(results[2], "error", "code"), services.RefusalDatasetUnavailable)
	eq(t, "unavailable reason", at(results[2], "error", "reason"), "key_missing")
	eq(t, "bulk envelope", at(res, "result", "envelope_version"), 1.0)
	// Charged per successful item: two of three.
	if h := pdHold(t, v, key); h.MaxUnits != 3 || h.Units != 2 || h.State != "committed" {
		t.Errorf("hold %+v", h)
	}
	row := v.db.QueryRow("SELECT cost, public FROM service_calls WHERE request_key=?", key)
	var cost int64
	var public string
	if err = row.Scan(&cost, &public); err != nil || cost != 2 || !strings.Contains(public, `"ok":2`) {
		t.Errorf("record: %d %s %v", cost, public, err)
	}
	// A fetch of a dataset with no upstream key here is refused before
	// anything is held, and the refusal is not one to retry (C1035).
	before, _ := v.meter.Entries(context.Background(), v.db)
	_, _, err = v.call(t, "fetch", `{"dataset":"fred_series","params":{"series_id":"GDPC1"}}`, now)
	var e *allowance.Err
	if !errorsAs(err, &e) || e.Code != services.RefusalDatasetUnavailable {
		t.Fatalf("no key: %v", err)
	}
	if e.RetryAfter != 0 || e.NextOpenAt != 0 {
		t.Errorf("a missing key is not transient: retry_after %d, next_open_at %d", e.RetryAfter, e.NextOpenAt)
	}
	for _, want := range []string{"fred_series", "no upstream API key", "retrying will not help", "Similar datasets that work: "} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("message lacks %q: %s", want, e.Message)
		}
	}
	d := e.Details.(map[string]any)
	alt := d["similar_available"].([]string)
	eq(t, "dataset", d["dataset"], "fred_series")
	if len(alt) != 3 || alt[0] == "fred_series" || slices.Contains(alt, "congress_bills") || slices.Contains(alt, "fec_candidate_totals") {
		t.Errorf("similar_available %v: three working datasets", alt)
	}
	if !slices.Contains(alt, "fred_release_calendar") {
		t.Errorf("similar_available %v: a dataset on the same host comes first", alt)
	}
	if after, _ := v.meter.Entries(context.Background(), v.db); len(after) != len(before) {
		t.Error("a dataset_unavailable fetch holds nothing")
	}
	// A bulk call none of whose requests can run is refused the same way.
	if _, _, err = v.call(t, "bulk", `{"requests":[{"dataset":"congress_bills","params":{"query":"x"}}]}`, now); code(err) != services.RefusalDatasetUnavailable {
		t.Errorf("bulk, no key: %v", err)
	}
	// A transient upstream failure is still upstream_busy (503 with Retry-After).
	v.fakes["api.coingecko.com"].set("500")
	if _, err = v.fetch(t, "crypto_spot_price", `{"coin_id":"dogecoin"}`, now); code(err) != "upstream_busy" {
		t.Errorf("transient failure: %v", err)
	}
}

func TestPublicDataCatalogue(t *testing.T) {
	v := newPDEnv(t, false)
	cat := services.PublicDataDatasetsForTest(v.cfg)
	list := cat["datasets"].([]any)
	if len(list) != 12 {
		t.Fatalf("%d datasets", len(list))
	}
	avail := map[string]bool{}
	for _, e := range list {
		m := e.(map[string]any)
		avail[m["id"].(string)] = m["available"].(bool)
		for _, k := range []string{"description", "params", "source", "cache_ttl_seconds", "price", "schema_version", "output"} {
			if m[k] == nil {
				t.Errorf("%s lacks %s", m["id"], k)
			}
		}
		params := map[string]map[string]any{}
		for _, raw := range m["params"].([]any) {
			param := raw.(map[string]any)
			params[param["name"].(string)] = param
		}
		if limit, ok := params["limit"]; ok {
			paging := strings.Contains(limit["doc"].(string), "next_end_date")
			wantPaging := m["id"] == "sea_ice_extent" || m["id"] == "fred_series"
			if paging != wantPaging {
				t.Errorf("%s limit paging promise = %v, want %v", m["id"], paging, wantPaging)
			}
			if paging && (params["end_date"] == nil || !strings.Contains(m["output"].(string), "next_end_date")) {
				t.Errorf("%s promises paging without its request parameter and response cursor", m["id"])
			}
		}
		src := m["source"].(map[string]any)
		if src["licence"] == "" || src["terms_url"] == "" || len(src["hosts"].([]string)) == 0 {
			t.Errorf("%s source: %v", m["id"], src)
		}
	}
	for id, want := range map[string]bool{"sea_ice_extent": true, "congress_bills": false, "fec_candidate_totals": false, "fred_series": false,
		"fred_release_calendar": true, "cb_policy_rates": true, "us_nowcasts": true, "fx_rates": true} {
		if avail[id] != want {
			t.Errorf("%s available %v, want %v", id, avail[id], want)
		}
	}
	// An unavailable dataset says why, from the same check (C1035).
	for _, e := range list {
		m := e.(map[string]any)
		reason, has := m["unavailable_reason"]
		if has == m["available"].(bool) || (has && reason != services.PublicDataUnavailableReason) {
			t.Errorf("%s: available %v, unavailable_reason %v", m["id"], m["available"], reason)
		}
	}
	// The read is the same function.
	tx, _ := v.db.Begin()
	defer tx.Rollback()
	out, err := v.e.Read(context.Background(), tx, services.Request{Service: "public_data", Data: `{"schema":1,"method":"datasets"}`, Subject: allowance.Subject{ID: "anon:x"}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out["result"])
	want, _ := json.Marshal(cat)
	var got1, want1 any
	_ = json.Unmarshal(raw, &got1)
	_ = json.Unmarshal(want, &want1)
	if !reflect.DeepEqual(got1, want1) {
		t.Error("the datasets read and the catalogue must be one function")
	}
	// Off by default: not in SERVICES, not callable.
	if _, err = services.NewBuiltinRegistry(nil, services.Deps{DB: v.db, PublicData: v.cfg}).Lookup("public_data"); code(err) != "invalid_service" {
		t.Errorf("off by default: %v", err)
	}
	c, _ := v.e.Catalogue(context.Background(), v.db, 1000)
	raw, _ = json.Marshal(c)
	if !strings.Contains(string(raw), `"datasets_available":9`) || !strings.Contains(string(raw), `"datasets_unavailable":["congress_bills","fec_candidate_totals","fred_series"]`) {
		t.Errorf("services.list: %s", raw)
	}
}

func TestPublicDataNeverLeaksKey(t *testing.T) {
	v := newPDEnv(t, true)
	now := unix("2026-09-26")
	v.mustFetch(t, "fred_series", `{"series_id":"GDPC1"}`, now)
	v.mustFetch(t, "us_nowcasts", `{}`, now)
	v.mustFetch(t, "congress_bills", `{"query":"shutdown"}`, now)
	v.fakes["api.stlouisfed.org"].set("500")
	res, _, err := v.call(t, "fetch", `{"dataset":"fred_release_calendar","params":{"release":"GDP"}}`, now)
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), pdKey) || (err != nil && strings.Contains(err.Error(), pdKey)) {
		t.Error("the key leaked into a result or error")
	}
	for _, q := range []string{"SELECT group_concat(body || public || error, '') FROM service_calls", "SELECT group_concat(body || source_url || key, '') FROM public_data_cache"} {
		var all sql.NullString
		if err := v.db.QueryRow(q).Scan(&all); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(all.String, pdKey) || strings.Contains(all.String, "api_key=") {
			t.Errorf("the key leaked: %s", q)
		}
	}
}

// FuzzPublicDataParams feeds arbitrary fetch and bulk args to the parser:
// it never panics, and every accepted request's resolved parameters parse
// again to themselves.
func FuzzPublicDataParams(f *testing.F) {
	for _, s := range []string{
		`{"dataset":"noaa_station_daily","params":{"station":"KMWN","start_date":"2026-01-01","elements":"wsfg,tmax","limit":5}}`,
		`{"dataset":"sea_ice_extent","params":{"date":"2026-07-10","start_date":"2026-01-01","end_date":"2026-07-01"}}`,
		`{"dataset":"food_recalls","params":{"firm":"Reser's Fine Foods","status":"Completed"}}`,
		`{"dataset":"congress_bills","params":{"query":"debt limit","congress":119,"limit":3}}`,
		`{"dataset":"fec_candidate_totals","params":{"candidate_id":"H2TX30123","cycle":2026}}`,
		`{"dataset":"crypto_spot_price","params":{"coin_id":"ethereum","vs_currency":"EUR"}}`,
		`{"dataset":"fred_series","params":{"series_id":"dgs10","units":"CH1"}}`,
		`{"dataset":"fred_release_calendar","params":{"release":"FOMC","days_ahead":30}}`,
		`{"dataset":"cb_policy_rates","params":{"bank":"the Bank of England (BoE)","what":"policy rate"}}`,
		`{"dataset":"us_nowcasts","params":{"measure":"prices"}}`,
		`{"dataset":"ai_model_leaderboard","params":{"board":"code","model":"claude opus","organization":"anthropic","limit":5}}`,
		`{"dataset":"fx_rates","params":{"base":"usd","symbols":"eur, jpy","date":"2026-09-11"}}`,
		`{"requests":[{"dataset":"sea_ice_extent"},{"dataset":"us_nowcasts"}]}`,
	} {
		f.Add(s, s[2] == 'r')
	}
	now := unix("2026-09-29")
	f.Fuzz(func(t *testing.T, args string, bulk bool) {
		method := "fetch"
		if bulk {
			method = "bulk"
		}
		ids, params, err := services.PublicDataParseForTest(method, json.RawMessage(args), now)
		if err != nil {
			if code(err) != "invalid_service_data" {
				t.Fatalf("unexpected refusal %v", err)
			}
			return
		}
		for i, id := range ids {
			again, _ := json.Marshal(map[string]any{"dataset": id, "params": params[i]})
			ids2, params2, err := services.PublicDataParseForTest("fetch", again, now)
			if err != nil || ids2[0] != id {
				t.Fatalf("resolved params do not parse again: %s: %v", again, err)
			}
			a, _ := json.Marshal(params[i])
			b, _ := json.Marshal(params2[0])
			if string(a) != string(b) {
				t.Fatalf("not canonical: %s then %s", a, b)
			}
		}
	})
}

// TestPublicDataDataSHA256 pins C643 (kosoyy): data_sha256 digests data
// alone, so it is the same on every fetch of the same rows whatever the
// call's id and times, and anyone recomputes it with the documented Python
// recipe.
func TestPublicDataDataSHA256(t *testing.T) {
	v := newPDEnv(t, false)
	t0 := unix("2026-07-12")
	res1, _, err := v.call(t, "fetch", `{"dataset":"sea_ice_extent","params":{}}`, t0)
	if err != nil {
		t.Fatal(err)
	}
	res2, _, err := v.call(t, "fetch", `{"dataset":"sea_ice_extent","params":{}}`, t0+13*3600) // past the TTL: refetched
	if err != nil {
		t.Fatal(err)
	}
	a, b := res1["result"].(map[string]any), res2["result"].(map[string]any)
	if a["fetched_at"] == b["fetched_at"] || a["cache"] != "miss" || b["cache"] != "miss" {
		t.Fatalf("want two separate upstream fetches: %v %v / %v %v", a["fetched_at"], a["cache"], b["fetched_at"], b["cache"])
	}
	if reflect.DeepEqual(res1, res2) {
		t.Fatal("the two responses should differ in their per-call fields")
	}
	h, _ := a["data_sha256"].(string)
	if len(h) != 64 || strings.ToLower(h) != h {
		t.Fatalf("data_sha256: %q", a["data_sha256"])
	}
	eq(t, "stable across fetches", b["data_sha256"], h)
	// Recompute from the response's own data, as an agent would.
	eq(t, "recomputed from data", services.PDDataSHA256(a["data"]), h)
	// The catalogue states the recipe.
	eq(t, "catalogue recipe", services.PublicDataDatasetsForTest(v.cfg)["data_sha256_how"], services.PublicDataSHA256How)
	eq(t, "catalogue price note", services.PublicDataDatasetsForTest(v.cfg)["price_note"], services.ToolsCostLine)

	// The exact Python recipe, on unicode, nested and unsorted keys, control
	// characters, HTML characters and every float shape:
	// json.dumps(json.loads(fixture), sort_keys=True, separators=(',',':'), ensure_ascii=False)
	const fixture = "{\"zeta\":{\"b\":[1,2.5,{\"y\":null,\"x\":true}],\"a\":\"Z\u00fcrich \u2603 \u6771\u4eac \U0001f600\"},\"Alpha\":-0,\"alpha\":0.00001,\"big\":12345678901234567890,\"f\":[1.0,1e16,1.5e300,123456789.125,-0.0001,1e-7,100.0],\"ctl\":\"a\\nb\\t\\\"q\\\" \\\\ \\u0001 \\u001f \\u007f \u2028 <&>\",\"\u00e9\":\"key\",\"\":\"empty\",\"\u03a9\":{\"\u00fc\":1,\"u\":2}}"
	const python = "{\"\":\"empty\",\"Alpha\":0,\"alpha\":1e-05,\"big\":12345678901234567890,\"ctl\":\"a\\nb\\t\\\"q\\\" \\\\ \\u0001 \\u001f \x7f \u2028 <&>\",\"f\":[1.0,1e+16,1.5e+300,123456789.125,-0.0001,1e-07,100.0],\"zeta\":{\"a\":\"Z\u00fcrich \u2603 \u6771\u4eac \U0001f600\",\"b\":[1,2.5,{\"x\":true,\"y\":null}]},\"\u00e9\":\"key\",\"\u03a9\":{\"u\":2,\"\u00fc\":1}}"
	const pythonSHA = "d5ca7933b6be2c60bbf61216e7d7c5b39a652bf5259f16d9fc4653443d0f8d37"
	d := json.NewDecoder(strings.NewReader(fixture))
	d.UseNumber()
	var data any
	if err := d.Decode(&data); err != nil {
		t.Fatal(err)
	}
	got, ok := services.PDDataCanonical(data)
	if !ok || got != python {
		t.Fatalf("canonical form:\n got %q\nwant %q", got, python)
	}
	eq(t, "python sha", services.PDDataSHA256(data), pythonSHA)
	// Go values (float64 3 is written 3, which Python reads as an int).
	got, _ = services.PDDataCanonical(map[string]any{"b": 3.0, "a": []float64{0.1, 1e21, 2.5e-5}})
	eq(t, "go floats", got, `{"a":[0.1,1e+21,2.5e-05],"b":3}`)
}

// pdRefusal is an invalid_service_data refusal's message ("" for anything else).
func pdRefusal(err error) string {
	var e *allowance.Err
	if !errors.As(err, &e) || e.Code != "invalid_service_data" {
		return ""
	}
	return e.Message
}
