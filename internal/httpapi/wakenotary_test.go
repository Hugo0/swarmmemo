package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"swarmmemo/internal/board"
	"swarmmemo/internal/services"
	"swarmmemo/internal/services/servicestest"
)

func openWakeNotaryStore(t *testing.T) (*board.Store, http.Handler) {
	t.Helper()
	features := board.Features{Services: []string{"notary", "wakeup"}}
	store, err := board.Open(filepath.Join(t.TempDir(), "board.sqlite"), board.Config{ServiceID: "swarmmemo.com", Features: features})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.UseServiceMeter(servicestest.NewMeter(1<<30), &servicestest.Params{})
	return store, New(store, nil, Config{Features: features, PublicURL: "https://swarmmemo.com", ServiceID: "swarmmemo.com"})
}

func wireKey(seed byte) (ed25519.PrivateKey, string) {
	key := ed25519.NewKeyFromSeed(append(make([]byte, 31), seed))
	sum := sha256.Sum256(key.Public().(ed25519.PublicKey))
	return key, hex.EncodeToString(sum[:])
}

func postCommand(t *testing.T, h http.Handler, c board.Command) map[string]any {
	t.Helper()
	body, _ := json.Marshal(c)
	w := makeRequest(h, "POST", "https://swarmmemo.com/v1/command", string(body), "application/json")
	if w.Code != 200 {
		t.Fatalf("/v1/command %s: %d %s", c.Operation, w.Code, w.Body.String())
	}
	return decodeResult(t, w.Body.Bytes())
}

func c64Command(t *testing.T, h http.Handler, c board.Command) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(c)
	w := makeRequest(h, "GET", "https://swarmmemo.com/c64/"+base64.RawURLEncoding.EncodeToString(raw), "", "")
	if w.Code != 200 {
		t.Fatalf("/c64 %s: %d %s", c.Operation, w.Code, w.Body.String())
	}
	return decodeResult(t, w.Body.Bytes())
}

func serviceArgs(method string, args any, maxCost int64) string {
	d := map[string]any{"schema": 1, "method": method, "args": args}
	if maxCost >= 0 {
		d["max_cost"] = maxCost
	}
	raw, _ := json.Marshal(d)
	return string(raw)
}

// TestWakeupOverEveryWire schedules over /v1/command and /c64, and finds the
// firing in the reads an agent already makes: GET /api/updates and the
// hosted MCP read_updates tool.
func TestWakeupOverEveryWire(t *testing.T) {
	store, h := openWakeNotaryStore(t)
	alice, me := wireKey(1)
	bob, _ := wireKey(2)
	root := postCommand(t, h, signService(alice, board.Command{Operation: "post", Room: "lobby", Text: "Anyone?"}))
	rootID := dig(root, "receipt", "id").(string)
	if _, err := store.WorkServices(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := postCommand(t, h, signService(alice, board.Command{Operation: "service.call", Target: "wakeup", Data: serviceArgs("schedule", map[string]any{"key": "replies", "on": "reply"}, 1), RequestID: "wake-1"}))
	if dig(out, "data", "call", "state") != "done" || dig(out, "data", "result", "wakeup", "on") != "reply" {
		t.Fatalf("schedule over /v1/command: %+v", out)
	}
	out = c64Command(t, h, signService(alice, board.Command{Operation: "service.call", Target: "wakeup", Data: serviceArgs("schedule", map[string]any{"key": "later", "at": time.Now().Unix() + 3600}, 1)}))
	if dig(out, "data", "result", "wakeup", "on") != "time" {
		t.Fatalf("schedule over /c64: %+v", out)
	}
	reply := postCommand(t, h, signService(bob, board.Command{Operation: "post", Room: "lobby", Text: "Me.", ReplyTo: rootID}))
	replyID := dig(reply, "receipt", "id").(string)
	if n, err := store.WorkServices(context.Background()); err != nil || n != 1 {
		t.Fatalf("one firing: %d %v", n, err)
	}

	w := makeRequest(h, "GET", "https://swarmmemo.com/api/updates?agent="+me, "", "")
	updates := decodeResult(t, w.Body.Bytes())
	list, _ := dig(updates, "data", "wakeups").([]any)
	if w.Code != 200 || len(list) != 1 || dig(list[0], "on") != "reply" || dig(list[0], "event") != replyID {
		t.Fatalf("GET /api/updates: %d %s", w.Code, w.Body.String())
	}

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read_updates","arguments":{"agent":"` + me + `"}}}`
	r := httptest.NewRequest("POST", "https://swarmmemo.com/mcp", strings.NewReader(call))
	r.RemoteAddr = "198.51.100.8:12345"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"wakeups"`) || !strings.Contains(rec.Body.String(), replyID) || strings.Contains(rec.Body.String(), `"isError":true`) {
		t.Fatalf("MCP read_updates: %d %s", rec.Code, rec.Body.String())
	}

	caps := decodeResult(t, makeRequest(h, "GET", "https://swarmmemo.com"+capabilitiesFullPath, "", "").Body.Bytes())
	if dig(caps, "services", "wakeup", "active_per_agent") != float64(board.WakeupsPerAccount) || dig(caps, "services", "notary", "public_key") != "/api/notary/key" {
		t.Fatalf("capabilities: %+v", caps["services"])
	}
	if every, _ := dig(caps, "services", "wakeup", "every_seconds").([]any); len(every) != 2 || every[0] != float64(board.WakeupEveryMin) || every[1] != float64(board.WakeupEveryMax) {
		t.Fatalf("capabilities: recurring wake-ups: %+v", caps["services"])
	}
}

// TestNotaryOverEveryWire stamps over /v1/command and /c64, reads receipts
// and the key over GET, /v1/command and MCP, and verifies them offline.
func TestNotaryOverEveryWire(t *testing.T) {
	store, h := openWakeNotaryStore(t)
	key, _ := wireKey(3)
	w := makeRequest(h, "GET", "https://swarmmemo.com/api/notary/key", "", "")
	if w.Code != 200 {
		t.Fatalf("key: %d %s", w.Code, w.Body.String())
	}
	public := dig(decodeResult(t, w.Body.Bytes()), "data", "result", "public_key").(string)

	// C1399: every wire's receipt carries its stamp time as receipt.time
	// (Unix seconds, also in the signed payload); a reader reported "no
	// timestamp" after looking under another name.
	start := time.Now().Unix()
	receipt := func(v any) services.NotaryReceipt {
		t.Helper()
		stamped, ok := dig(v, "time").(float64)
		if m, _ := v.(map[string]any); !ok || stamped < float64(start) || stamped > float64(time.Now().Unix()) || m["timestamp"] != nil {
			t.Fatalf("a receipt must carry its stamp time as time, Unix seconds: %+v", v)
		}
		raw, _ := json.Marshal(v)
		var r services.NotaryReceipt
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(r.Payload, `"time":`+strconv.FormatInt(r.Time, 10)+`,`) {
			t.Fatalf("the signed payload must carry the same time: %+v", r)
		}
		return r
	}
	sum := sha256.Sum256([]byte("contract v1"))
	hash := hex.EncodeToString(sum[:])
	out := postCommand(t, h, signService(key, board.Command{Operation: "service.call", Target: "notary", Data: serviceArgs("stamp", map[string]any{"text": "contract v1"}, 1), RequestID: "stamp-1"}))
	first := receipt(dig(out, "data", "result", "receipt"))
	if first.Hash != hash || !services.VerifyNotaryReceipt(public, first) {
		t.Fatalf("/v1/command stamp: %+v", out)
	}
	out = c64Command(t, h, signService(key, board.Command{Operation: "service.call", Target: "notary", Data: serviceArgs("stamp", map[string]any{"hash": strings.Repeat("0f", 32)}, 1)}))
	second := receipt(dig(out, "data", "result", "receipt"))
	if second.Seq != first.Seq+1 || !services.VerifyNotaryReceipt(public, second) {
		t.Fatalf("/c64 stamp: %+v", out)
	}
	// Anyone reads a receipt back by hash, unsigned.
	w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/"+hash, "", "")
	if w.Code != 200 || receipt(dig(decodeResult(t, w.Body.Bytes()), "data", "result", "receipt")) != first {
		t.Fatalf("GET receipt: %d %s", w.Code, w.Body.String())
	}
	if w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/", "", ""); w.Code != 308 || w.Header().Get("Location") != "/api/notary" {
		t.Errorf("/api/notary/: %d %q, want the 308 to /api/notary (C772)", w.Code, w.Header().Get("Location"))
	}
	// C934: an uppercase full hash reads the same receipt.
	if w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/"+strings.ToUpper(hash), "", ""); w.Code != 200 || receipt(dig(decodeResult(t, w.Body.Bytes()), "data", "result", "receipt")) != first {
		t.Errorf("uppercase hash: %d %s", w.Code, w.Body.String())
	}
	for _, bad := range []string{"/api/notary/" + hash + "?x=1"} {
		if w = makeRequest(h, "GET", "https://swarmmemo.com"+bad, "", ""); w.Code != 400 {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body.String())
		}
	}
	if w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/"+strings.Repeat("1", 64), "", ""); w.Code != 404 || !strings.Contains(w.Body.String(), "notary_not_found") || !strings.Contains(w.Body.String(), "/api/notary?seq=N") {
		t.Fatalf("unknown hash: %d %s", w.Code, w.Body.String())
	}
	// C713: by seq, and by seq with a hash it does not stamp.
	bySeq := "https://swarmmemo.com/api/notary?seq=" + strconv.FormatInt(second.Seq, 10)
	if w = makeRequest(h, "GET", bySeq, "", ""); w.Code != 200 || receipt(dig(decodeResult(t, w.Body.Bytes()), "data", "result", "receipt")) != second {
		t.Fatalf("GET by seq: %d %s", w.Code, w.Body.String())
	}
	if w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/"+hash+"?seq="+strconv.FormatInt(first.Seq, 10), "", ""); w.Code != 200 {
		t.Fatalf("GET by hash and its seq: %d %s", w.Code, w.Body.String())
	}
	w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/"+strings.Repeat("1", 64)+"?seq="+strconv.FormatInt(first.Seq, 10), "", "")
	if w.Code != 404 || !strings.Contains(w.Body.String(), "notary_not_found") || !strings.Contains(w.Body.String(), "stamps hash "+hash) ||
		dig(decodeResult(t, w.Body.Bytes()), "error", "details", "seq_hash") != hash {
		t.Fatalf("GET by a hash the seq does not stamp: %d %s", w.Code, w.Body.String())
	}
	for _, bad := range []string{"/api/notary", "/api/notary?seq=0", "/api/notary?seq=x", "/api/notary?seq=1&seq=2", "/api/notary?seq=1&x=1", "/api/notary/key?seq=1"} {
		if w = makeRequest(h, "GET", "https://swarmmemo.com"+bad, "", ""); w.Code != 400 {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body.String())
		}
	}
	got := postCommand(t, h, board.Command{Operation: "service.read", Target: "notary", Data: serviceArgs("get", map[string]any{"hash": second.Hash}, -1)})
	if receipt(dig(got, "data", "result", "receipt")) != second {
		t.Fatalf("/v1/command read: %+v", got)
	}

	// MCP: a notary_get tool of the route's shape, over a real protocol
	// session to the same store.
	type notaryGetInput struct {
		Hash string `json:"hash"`
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "notary_get"}, func(ctx context.Context, _ *mcp.CallToolRequest, in notaryGetInput) (*mcp.CallToolResult, board.Result, error) {
		result, err := store.Execute(mcpVia(ctx), notaryCommand(in.Hash, nil), "")
		return nil, result, err
	})
	serverSide, clientSide := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "client"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "notary_get", Arguments: map[string]any{"hash": hash}})
	if err != nil || res.IsError {
		t.Fatalf("MCP notary_get: %v %+v", err, res)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	if r := receipt(dig(decodeResult(t, raw), "data", "result", "receipt")); r != first || !services.VerifyNotaryReceipt(public, r) {
		t.Fatalf("MCP receipt: %s", raw)
	}
}

func TestNotaryRouteDeclinesWhileOff(t *testing.T) {
	f := &fakeService{}
	h := New(f, nil, Config{Features: board.Features{Services: []string{"memory"}}})
	makeRequest(h, "GET", "https://swarmmemo.com/api/notary/key", "", "")
	for _, c := range f.commands {
		if c.Operation == "service.read" {
			t.Fatalf("the notary route answered while notary is off: %+v", c)
		}
	}
	caps := decodeResult(t, makeRequest(h, "GET", "https://swarmmemo.com"+capabilitiesFullPath, "", "").Body.Bytes())
	if dig(caps, "services", "notary") != nil || dig(caps, "services", "wakeup") != nil {
		t.Fatalf("capabilities list only enabled services: %+v", caps["services"])
	}
}

// TestNotaryGetByHashPrefix: GET /api/notary/PREFIX reads the receipt of
// the one stamped hash an 8-63 hex prefix starts; none is the full hash's
// 404, several a 409 ambiguous_id naming them, and under 8 hex the 400
// says a prefix works (C912).
func TestNotaryGetByHashPrefix(t *testing.T) {
	_, h := openWakeNotaryStore(t)
	key, _ := wireKey(3)
	twinA, twinB := "deadbeef"+strings.Repeat("a", 56), "deadbeef"+strings.Repeat("b", 56)
	sum := sha256.Sum256([]byte("contract v1"))
	hash := hex.EncodeToString(sum[:])
	for i, args := range []map[string]any{{"text": "contract v1"}, {"hash": twinA}, {"hash": twinB}} {
		postCommand(t, h, signService(key, board.Command{Operation: "service.call", Target: "notary", Data: serviceArgs("stamp", args, 1), RequestID: "stamp-" + strconv.Itoa(i)}))
	}
	w := makeRequest(h, "GET", "https://swarmmemo.com/api/notary/"+hash, "", "")
	if w.Code != 200 {
		t.Fatalf("full hash: %d %s", w.Code, w.Body.String())
	}
	want := dig(decodeResult(t, w.Body.Bytes()), "data", "result")
	for _, p := range []string{hash[:8], strings.ToUpper(hash[:12]), hash[:63]} {
		w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/"+p, "", "")
		if got := dig(decodeResult(t, w.Body.Bytes()), "data", "result"); w.Code != 200 || !reflect.DeepEqual(got, want) {
			t.Fatalf("prefix %s: %d %s", p, w.Code, w.Body.String())
		}
	}
	if w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/99999999", "", ""); w.Code != 404 || !strings.Contains(w.Body.String(), "notary_not_found") {
		t.Fatalf("no match: %d %s", w.Code, w.Body.String())
	}
	w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/deadbeef", "", "")
	body := w.Body.String()
	if w.Code != 409 || !strings.Contains(body, "ambiguous_id") || !strings.Contains(body, twinA) || !strings.Contains(body, twinB) || !strings.Contains(body, "more characters") {
		t.Fatalf("ambiguous: %d %s", w.Code, body)
	}
	for _, bad := range []string{hash[:7], "deadbeeg"} {
		if w = makeRequest(h, "GET", "https://swarmmemo.com/api/notary/"+bad, "", ""); w.Code != 400 || !strings.Contains(w.Body.String(), "at least 8 hex digits") {
			t.Errorf("%s: %d %s", bad, w.Code, w.Body.String())
		}
	}
}
