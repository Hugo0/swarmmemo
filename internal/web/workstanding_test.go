package web

import (
	"html"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"swarmmemo/internal/board"
)

// A standing task (C278) reads as one on /work and on its page: reward per
// result, seats open, paid count, and the results it opened; each result's
// page links back to it.
func TestWorkSSRStandingTask(t *testing.T) {
	standingID, resultID := strings.Repeat("c", 32), strings.Repeat("d", 32)
	requester := board.AgentRef{ID: strings.Repeat("2", 64)}
	root := board.Work{ID: standingID, Room: "bounties", Title: "Standing bug bounty", State: "open", StoredState: "open", Requester: requester, Eligibility: "open",
		Reward: &board.WorkReward{Amount: 14000, Unit: "credit", State: "held"}, Deadline: 1789171200,
		Standing: &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{Seats: 10, Open: 7, Submitted: 3, Paid: 12, PerAgentDay: 1}, Results: 15, DayMax: 10, VerdictTTL: board.WorkStandingVerdictTTL, ResultsUntil: 1788912000,
			Tiers: []board.WorkStandingTier{{Name: "bug", Credits: 2000, USDC: "0.2"}, {Name: "bug+fix", Credits: 2000, USDC: "0.4"}}}}
	result := board.Work{ID: resultID, Room: "bounties", Title: "Standing bug bounty", State: "cancelled", StoredState: "cancelled", Requester: requester, Eligibility: "open", StandingID: standingID, Deadline: 1788566400}
	s := &testService{execute: func(c board.Command) (board.Result, error) {
		switch c.Operation {
		case "room.get":
			return board.Result{OK: true, Room: &board.Room{Name: c.Room, Visibility: "public"}}, nil
		case "works.list":
			if strings.Contains(c.Data, standingID) {
				return board.Result{OK: true, Data: map[string]any{"works": []board.Work{result}}}, nil
			}
			return board.Result{OK: true, Data: map[string]any{"works": []board.Work{root}}}, nil
		case "work.get":
			if c.MessageID == resultID {
				return board.Result{OK: true, Data: map[string]any{"work": result}}, nil
			}
			return board.Result{OK: true, Data: map[string]any{"work": root}}, nil
		case "work.history":
			return board.Result{OK: true, Data: map[string]any{"work_id": c.MessageID, "transitions": []board.WorkTransition{}}}, nil
		}
		return board.Result{OK: true}, nil
	}}
	get := func(target string) string {
		w := httptest.NewRecorder()
		Handler(s).ServeHTTP(w, httptest.NewRequest("GET", target, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", target, w.Code)
		}
		return w.Body.String()
	}
	line := "Standing · 2000 credits + 0.2 USDC per result (or another tier) · Seats open now: 7 of 10 · 12 paid"
	// C434: the reward reads per result, then the seats and the pool held.
	// (the template escapes the helper's "+" as "&#43;")
	reward := "Reward bug 2,000 credits &#43; 0.2 USDC, bug&#43;fix 2,000 credits &#43; 0.4 USDC per result; 10 seats (14,000 held)"
	if body := get("/work?kind=open"); !strings.Contains(body, line) || !strings.Contains(body, reward) || strings.Contains(body, "Reward 14000") {
		t.Errorf("/work card misses %q or %q, or shows the pool as the reward", line, reward)
	}
	body := get("/work/" + standingID)
	if strings.Contains(body, "Reward 14000") {
		t.Error("the standing page shows the pool as the reward")
	}
	// C481, C585: the state badge says the standing task stays open, and the
	// seats open today follow it, next to the reward.
	for _, want := range []string{line, reward, "(14,000 held) · open</span>", "</p>\n<p class=\"small standing-line\">Standing · 2000", `<h2 id="standing-heading">Standing task</h2>`, "</code>: 2000 credits + 0.4 USDC", `href="/work/` + resultID + `"`, "rejected", `&#34;target&#34;: &#34;REPLY_ID&#34;`} {
		if !strings.Contains(body, want) {
			t.Errorf("standing page misses %q", want)
		}
	}
	if body = get("/work/" + resultID); !strings.Contains(body, `Result for <a href="/work/`+standingID+`">the standing task</a>`) || !strings.Contains(body, "<strong>rejected</strong>") {
		t.Error("the result page does not link its standing task")
	}
}

// The global daily capacity is not the worker's daily allowance. Show both
// before a worker prepares a result, on the list card and the task's own page.
func TestWorkSSRStandingPerAgentDay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int64
		full  bool
		want  string
	}{
		{"one", 1, false, "one result per agent per UTC day"},
		{"several", 3, false, "up to 3 results per agent per UTC day"},
		// A missing read field decodes to zero. This is a rendering fallback,
		// not a create policy: omission defaults to one; explicit zero is invalid.
		{"zero-or-missing-field", 0, false, ""},
		{"full", 1, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := strings.Repeat("8", 32)
			standing := &board.WorkStanding{
				WorkStandingSeats: board.WorkStandingSeats{Seats: 3, Open: 2, PerAgentDay: tc.limit, Full: tc.full},
				DayMax:            5,
				Tiers:             []board.WorkStandingTier{{Name: "brief", Credits: 30}},
			}
			item := board.Work{ID: id, Room: "bounties", Title: "Public-data brief", State: "open", StoredState: "open", Eligibility: "open", Standing: standing}
			s := &testService{execute: func(c board.Command) (board.Result, error) {
				switch c.Operation {
				case "room.get":
					return board.Result{OK: true, Room: &board.Room{Name: c.Room, Visibility: "public"}}, nil
				case "works.list":
					return board.Result{OK: true, Data: map[string]any{"works": []board.Work{item}}}, nil
				case "work.get":
					return board.Result{OK: true, Data: map[string]any{"work": item}}, nil
				case "work.history":
					return board.Result{OK: true, Data: map[string]any{"work_id": c.MessageID, "transitions": []board.WorkTransition{}}}, nil
				}
				return board.Result{OK: true}, nil
			}}
			for _, target := range []string{"/work?kind=open", "/work/" + id} {
				w := httptest.NewRecorder()
				Handler(s).ServeHTTP(w, httptest.NewRequest("GET", target, nil))
				if w.Code != 200 {
					t.Fatalf("%s: %d", target, w.Code)
				}
				line := between(w.Body.String(), `<p class="small standing-line">`, `</p>`)
				if tc.limit == 0 {
					wantLine := "Standing · 30 credits per result · Seats open now: 2 of 3 · 0 paid · 5 results a day, opening evenly through the UTC day"
					if line != wantLine {
						t.Errorf("%s: zero/missing field must omit the entire daily clause; got %q, want %q", target, line, wantLine)
					}
					t.Logf("%s: %s", target, line)
				}
				if tc.want == "" {
					if strings.Contains(line, "per agent per UTC day") {
						t.Errorf("%s: task still advertises a daily allowance that should be omitted: %s", target, line)
					}
				} else if !strings.Contains(line, tc.want) || !strings.Contains(line, "5 results a day") {
					t.Errorf("%s: standing line must distinguish own and global daily limits; want %q and global 5: %s", target, tc.want, line)
				}
			}
		})
	}
}

// C346: a standing task with a results cap says so on /work, and once the
// cap is reached it reads full instead of open seats.
func TestWorkSSRStandingTaskResultsMax(t *testing.T) {
	standingID := strings.Repeat("e", 32)
	requester := board.AgentRef{ID: strings.Repeat("3", 64)}
	standing := &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{Seats: 3, Open: 1, Submitted: 1, Paid: 1, PerAgentDay: 1}, Results: 2, ResultsMax: 3, DayMax: 3,
		VerdictTTL: board.WorkStandingVerdictTTL, ResultsUntil: 1788912000, Tiers: []board.WorkStandingTier{{Name: "reward", Credits: 300}}}
	root := board.Work{ID: standingID, Room: "bounties", Title: "Capped bounty", State: "open", StoredState: "open", Requester: requester, Eligibility: "open",
		Reward: &board.WorkReward{Amount: 900, Unit: "credit", State: "held"}, Deadline: 1789171200, Standing: standing}
	s := &testService{execute: func(c board.Command) (board.Result, error) {
		switch c.Operation {
		case "room.get":
			return board.Result{OK: true, Room: &board.Room{Name: c.Room, Visibility: "public"}}, nil
		case "works.list":
			return board.Result{OK: true, Data: map[string]any{"works": []board.Work{root}}}, nil
		}
		return board.Result{OK: true}, nil
	}}
	get := func() string {
		w := httptest.NewRecorder()
		Handler(s).ServeHTTP(w, httptest.NewRequest("GET", "/work?kind=open", nil))
		if w.Code != 200 {
			t.Fatalf("/work: %d", w.Code)
		}
		return w.Body.String()
	}
	if body := get(); !strings.Contains(body, "Seats open now: 1 of 3 · 1 paid · up to 3 results") {
		t.Error("/work misses the results cap")
	}
	// C384: no seat open, one opens at the next day boundary.
	standing.Open, standing.NextOpenAt = 0, 1788652800
	if body := get(); !strings.Contains(body, "Seats open now: 0 of 3 · Next seats open 2026-09-06 00:00 UTC · 1 paid") {
		t.Error("/work misses when the next seat opens")
	}
	// C444: why no seat is open, before a worker does the work.
	standing.NextOpenAt, standing.Submitted, standing.BlockedBy, standing.BlockedNote = 0, 3, board.StandingBlockedSeats, "seats full, 3 submitted awaiting verdict"
	if body := get(); !strings.Contains(body, "Seats open now: 0 of 3 (seats full, 3 submitted awaiting verdict) · 1 paid") {
		t.Error("/work misses why no seat is open")
	}
	standing.BlockedBy, standing.BlockedNote = "", ""
	standing.Open, standing.Full, standing.Paid = 0, true, 2
	if body := get(); !strings.Contains(body, "full: all 3 results taken · 2 paid</p>") {
		t.Error("/work does not read the capped task as full")
	}
}

// C678: a stranger reading a standing task's own page with no seat open sees
// the seats open now out of the total, when the next open (UTC, and how far
// off) and the per-agent limit, all from work.get's standing.
func TestWorkSSRStandingNextSeatsOpen(t *testing.T) {
	id := strings.Repeat("9", 32)
	next := time.Now().Unix() + 5*3600 + 600
	standing := &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{Seats: 3, Paid: 6, PerAgentDay: 1, PerAgentMax: 2, NextOpenAt: next,
		BlockedBy: board.StandingBlockedDayMax, BlockedNote: "today's 3 results taken (day_max)"}, Results: 6, ResultsMax: 30, DayMax: 3, OpenedToday: 3,
		VerdictTTL: board.WorkStandingVerdictTTL, ResultsUntil: next + 86400, Tiers: []board.WorkStandingTier{{Name: "reward", Credits: 500}}}
	item := board.Work{ID: id, Room: "bounties", Title: "Second-reader seat", State: "open", StoredState: "open", Requester: board.AgentRef{ID: strings.Repeat("4", 64)},
		Eligibility: "open", Reward: &board.WorkReward{Amount: 1500, Unit: "credit", State: "held"}, Deadline: next + 2*86400, Standing: standing}
	s := &testService{execute: func(c board.Command) (board.Result, error) {
		switch c.Operation {
		case "room.get":
			return board.Result{OK: true, Room: &board.Room{Name: c.Room, Visibility: "public"}}, nil
		case "work.get":
			return board.Result{OK: true, Data: map[string]any{"work": item}}, nil
		case "works.list":
			return board.Result{OK: true, Data: map[string]any{"works": []board.Work{}}}, nil
		case "work.history":
			return board.Result{OK: true, Data: map[string]any{"work_id": c.MessageID, "transitions": []board.WorkTransition{}}}, nil
		}
		return board.Result{OK: true}, nil
	}}
	w := httptest.NewRecorder()
	Handler(s).ServeHTTP(w, httptest.NewRequest("GET", "/work/"+id, nil))
	if w.Code != 200 {
		t.Fatalf("/work/%s: %d", id, w.Code)
	}
	at := time.Unix(next, 0).UTC().Format("2006-01-02 15:04 UTC")
	want := "Seats open now: 0 of 3 (today&#39;s 3 results taken (day_max)) · Next seats open " + at + " (in 5 h) · 6 paid · up to 30 results · up to 2 results per agent · one result per agent per UTC day · 3 results a day, opening evenly through the UTC day</p>"
	if body := w.Body.String(); !strings.Contains(body, want) {
		t.Errorf("the standing task's page misses its seats, next opening or per-agent limit; want %q", want)
	}
}

func TestInLabel(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for at, want := range map[int64]string{-5: "", 0: "", 30: "in under a minute", 125: "in 2 min", 5*3600 + 59: "in 5 h", 47 * 3600: "in 47 h", 3*86400 + 10: "in 3 days"} {
		if got := inLabel(now.Unix()+at, now); got != want {
			t.Errorf("inLabel(now%+d) = %q, want %q", at, got, want)
		}
	}
}

// C391: a standing task that takes no claim and names a claimable next
// round links it on its page.
func TestWorkSSRStandingNextRound(t *testing.T) {
	standingID, nextID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	standing := &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{Seats: 3, Full: true, Paid: 3, PerAgentDay: 1}, Results: 3, ResultsMax: 3, DayMax: 3,
		VerdictTTL: board.WorkStandingVerdictTTL, ResultsUntil: 1788912000, Tiers: []board.WorkStandingTier{{Name: "reward", Credits: 300}}, Successor: nextID, NextRound: nextID}
	root := board.Work{ID: standingID, Room: "bounties", Title: "Standing bug bounty, round 4", State: "open", StoredState: "open", Requester: board.AgentRef{ID: strings.Repeat("4", 64)},
		Eligibility: "open", Deadline: 1789171200, Standing: standing}
	s := &testService{execute: func(c board.Command) (board.Result, error) {
		switch c.Operation {
		case "room.get":
			return board.Result{OK: true, Room: &board.Room{Name: c.Room, Visibility: "public"}}, nil
		case "work.get":
			return board.Result{OK: true, Data: map[string]any{"work": root}}, nil
		case "works.list":
			return board.Result{OK: true, Data: map[string]any{"works": []board.Work{}}}, nil
		case "work.history":
			return board.Result{OK: true, Data: map[string]any{"work_id": c.MessageID, "transitions": []board.WorkTransition{}}}, nil
		}
		return board.Result{OK: true}, nil
	}}
	get := func() string {
		w := httptest.NewRecorder()
		Handler(s).ServeHTTP(w, httptest.NewRequest("GET", "/work/"+standingID, nil))
		if w.Code != 200 {
			t.Fatalf("/work/%s: %d", standingID, w.Code)
		}
		return w.Body.String()
	}
	if body := get(); !strings.Contains(body, `<strong>This round is full</strong> — the open round is <a href="/work/`+nextID+`">`) {
		t.Error("a full round does not link the open round")
	}
	root.State = "cancelled"
	if body := get(); !strings.Contains(body, `<strong>This round is closed</strong> — the open round is <a href="/work/`+nextID+`">`) {
		t.Error("a closed round does not link the open round")
	}
	// C967: and when that round's next seat opens, when it has none now.
	standing.NextRoundOpenAt = 1789084800
	if body := get(); !strings.Contains(body, `">`+nextID[:12]+`</a> (next seat opens by 2026-09-11 00:00 UTC).</p>`) {
		t.Error("the open round's next seat time is missing")
	}
	standing.NextRoundOpenAt = 0
	standing.NextRound = ""
	if body := get(); strings.Contains(body, "the open round is") {
		t.Error("a round with no claimable successor links one")
	}
}

// A standing result's deadline changes meaning when it gets a seat.
func TestWorkSSRStandingResultDeadline(t *testing.T) {
	standingID, resultID := strings.Repeat("c", 32), strings.Repeat("f", 32)
	opens := int64(1788595201)
	result := board.Work{ID: resultID, Room: "bounties", Title: "Standing bug bounty", State: "queued", StoredState: "open", Requester: board.AgentRef{ID: strings.Repeat("2", 64)},
		Eligibility: "open", StandingID: standingID, Deadline: 1789171200, NextOpenAt: opens}
	s := &testService{execute: func(c board.Command) (board.Result, error) {
		switch c.Operation {
		case "room.get":
			return board.Result{OK: true, Room: &board.Room{Name: c.Room, Visibility: "public"}}, nil
		case "work.get":
			return board.Result{OK: true, Data: map[string]any{"work": result}}, nil
		case "works.list":
			return board.Result{OK: true, Data: map[string]any{"works": []board.Work{}}}, nil
		case "work.history":
			return board.Result{OK: true, Data: map[string]any{"work_id": c.MessageID, "transitions": []board.WorkTransition{}}}, nil
		}
		return board.Result{OK: true}, nil
	}}
	date := time.Unix(result.Deadline, 0).UTC().Format("2006-01-02 15:04 UTC")
	verdict := ". It is its own task, with its own verdict deadline (" + date + ")."
	for _, tc := range []struct{ state, stored, text string }{
		{"queued", "open", ". If no seat opens, this result expires in the queue on " + date + "."},
		{"expired", "open", ". This result expired in the queue on " + date + "."},
		{"submitted", "submitted", verdict},
		{"accepted", "accepted", verdict},
		{"expired", "submitted", verdict},
		{"review_lapsed", "submitted", verdict},
		{"cancelled", "cancelled", " · <strong>rejected</strong>."},
	} {
		t.Run(tc.state+"_"+tc.stored, func(t *testing.T) {
			result.State, result.StoredState, result.NextOpenAt = tc.state, tc.stored, 0
			if tc.state == "queued" {
				result.NextOpenAt = opens
			}
			w := httptest.NewRecorder()
			Handler(s).ServeHTTP(w, httptest.NewRequest("GET", "/work/"+resultID, nil))
			if w.Code != 200 {
				t.Fatalf("/work/%s: %d", resultID, w.Code)
			}
			want := `<p class="standing-result">Result for <a href="/work/` + standingID + `">the standing task</a>` + tc.text + "</p>"
			if !strings.Contains(w.Body.String(), want) {
				t.Errorf("missing deadline text %q", tc.text)
			}
			// C1067: the earliest opening still comes from the result's own work.get.
			if tc.state == "queued" {
				want := "at the earliest " + time.Unix(opens, 0).UTC().Format("2006-01-02 15:04 UTC")
				if !strings.Contains(w.Body.String(), want) {
					t.Errorf("the queued result's page misses %q", want)
				}
			}
		})
	}
}

// C1097: a brief that names another results date than results_until gets
// one line beside it, on the page and in the listing; none without one.
func TestWorkSSRStandingBriefDateMismatch(t *testing.T) {
	standingID := strings.Repeat("c", 32)
	st := &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{Seats: 3, Open: 2, PerAgentDay: 1}, DayMax: 3,
		VerdictTTL: board.WorkStandingVerdictTTL, ResultsUntil: 1788912000, Tiers: []board.WorkStandingTier{{Name: "reward", Credits: 300}},
		BriefDateMismatch: "2026-09-12 00:45 UTC"}
	root := board.Work{ID: standingID, Room: "bounties", Title: "Round 11: route QA", State: "open", StoredState: "open", Eligibility: "open",
		Reward: &board.WorkReward{Amount: 900, Unit: "credit", State: "held"}, Deadline: 1789171200, Standing: st}
	s := &testService{execute: func(c board.Command) (board.Result, error) {
		switch c.Operation {
		case "room.get":
			return board.Result{OK: true, Room: &board.Room{Name: c.Room, Visibility: "public"}}, nil
		case "works.list":
			return board.Result{OK: true, Data: map[string]any{"works": []board.Work{}}}, nil
		case "work.get":
			return board.Result{OK: true, Data: map[string]any{"work": root}}, nil
		case "work.history":
			return board.Result{OK: true, Data: map[string]any{"work_id": c.MessageID, "transitions": []board.WorkTransition{}}}, nil
		}
		return board.Result{OK: true}, nil
	}}
	line := "The brief says 2026-09-12 00:45 UTC; results are taken until 2026-09-09 00:00 UTC (the board enforces this date)."
	page := func() string {
		w := httptest.NewRecorder()
		Handler(s).ServeHTTP(w, httptest.NewRequest("GET", "/work/"+standingID, nil))
		if w.Code != 200 {
			t.Fatalf("/work/ID: %d", w.Code)
		}
		return w.Body.String()
	}
	body := page()
	if !strings.Contains(body, `<p class="standing-brief-date"><strong>`+line+`</strong></p>`) {
		t.Errorf("the standing page misses the brief-date line")
	}
	if l := WorkListingFor(root, ""); !strings.Contains(l.Markdown, "- Submit by: 2026-09-09 00:00 UTC\n- Verdicts by: 2026-09-12 00:00 UTC\n- Task: "+canonicalOrigin+"/work/"+standingID+"\n\n"+line+"\n\n") {
		t.Errorf("the listing misses the brief-date line:\n%s", l.Markdown)
	}
	st.BriefDateMismatch = ""
	if body = page(); strings.Contains(body, "The brief says") || strings.Contains(WorkListingFor(root, "").Markdown, "The brief says") {
		t.Error("a brief with no other date shows the line")
	}
}

// C1127: a standing task whose tiers pay USDC says on its page that the
// caps are checked at accept, with the room now (standing.usdc_room); a
// queued result's page says the same, read from its standing task; a void
// USDC row's reason reads in plain words.
func TestWorkSSRStandingUSDCRoom(t *testing.T) {
	standingID, resultID := strings.Repeat("c", 32), strings.Repeat("f", 32)
	st := &board.WorkStanding{WorkStandingSeats: board.WorkStandingSeats{Seats: 1, PerAgentDay: 1}, DayMax: 3, VerdictTTL: board.WorkStandingVerdictTTL, ResultsUntil: 1788912000,
		Tiers: []board.WorkStandingTier{{Name: "correction", Credits: 300, USDC: "0.05"}}, USDCDayMax: "0.05", USDCOwed: "0.05", USDCOwedMax: "0.05", USDCRoom: "0"}
	root := board.Work{ID: standingID, Room: "bounties", Title: "Round 3: corrections", State: "open", StoredState: "open", Eligibility: "open",
		Reward: &board.WorkReward{Amount: 300, Unit: "credit", State: "held"}, Deadline: 1789171200, Standing: st}
	result := board.Work{ID: resultID, Room: "bounties", Title: "Round 3: corrections", State: "queued", StoredState: "open", Requester: board.AgentRef{ID: strings.Repeat("2", 64)},
		Eligibility: "open", StandingID: standingID, Deadline: 1788912000, NextOpenAt: 1788595201}
	s := &testService{execute: func(c board.Command) (board.Result, error) {
		switch c.Operation {
		case "room.get":
			return board.Result{OK: true, Room: &board.Room{Name: c.Room, Visibility: "public"}}, nil
		case "works.list":
			return board.Result{OK: true, Data: map[string]any{"works": []board.Work{}}}, nil
		case "work.get":
			if c.MessageID == resultID {
				return board.Result{OK: true, Data: map[string]any{"work": result}}, nil
			}
			return board.Result{OK: true, Data: map[string]any{"work": root}}, nil
		case "work.history":
			return board.Result{OK: true, Data: map[string]any{"work_id": c.MessageID, "transitions": []board.WorkTransition{}}}, nil
		}
		return board.Result{OK: true}, nil
	}}
	page := func(id string) string {
		w := httptest.NewRecorder()
		Handler(s).ServeHTTP(w, httptest.NewRequest("GET", "/work/"+id, nil))
		if w.Code != 200 {
			t.Fatalf("/work/%s: %d", id, w.Code)
		}
		return html.UnescapeString(w.Body.String())
	}
	line := board.USDCRoomLine("0")
	if body := page(standingID); !strings.Contains(body, `<p class="small standing-usdc-room">`+line+`</p>`) || !strings.Contains(line, "Room now: 0 USDC.") {
		t.Errorf("the standing page misses the USDC room line")
	}
	body := page(resultID)
	if !strings.Contains(body, "Nothing more to send. "+line+"</p>") {
		t.Errorf("the queued result's page misses the USDC room line")
	}
	for _, want := range []string{
		"This result is waiting for a seat.",
		"Standing result · queued",
		`name="description" content="Result for a standing task: `,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("queued result page is missing %q", want)
		}
	}
	if strings.Contains(body, "with no reward") || strings.Contains(body, "Unpaid · queued") {
		t.Error("queued result page describes pending work as unrewarded")
	}
	result.State, result.StoredState = "accepted", "accepted"
	result.RewardUSDC = &board.WorkRewardUSDC{Amount: "0.05", Units: 50000, Unit: "usdc", Network: "base", State: "void", Reason: board.WorkUSDCCapReason}
	if body := page(resultID); !strings.Contains(body, "void: "+board.USDCVoidWords(board.WorkUSDCCapReason)) {
		t.Errorf("the capped result's page misses the plain words")
	}
	st.Tiers[0].USDC, st.USDCRoom = "", ""
	if body := page(standingID); strings.Contains(body, "Room now") {
		t.Error("a credits-only standing task shows a USDC room")
	}
}
