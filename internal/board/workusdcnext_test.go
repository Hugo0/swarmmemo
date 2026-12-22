package board

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"swarmmemo/internal/allowance"
)

// C1047: once a USDC round's day_max is taken, the claimable lists (kind
// rewarded and earn, MCP find_work's default list too) leave it out but say
// in data.usdc_next when its next seat opens, so the front door never reads
// as "no USDC work".
func TestWorksListUSDCNext(t *testing.T) {
	s, _ := usdcStore(t)
	owner := keyFor(170)
	mintCredit(t, s, keyID(owner), allowance.Paid, 5000)
	id := rewardRequest(t, s, owner, "lobby")
	tiers := []any{map[string]any{"name": "bug", "credits": 100, "usdc": "0.10"}, map[string]any{"name": "big", "credits": 200, "usdc": "0.30"}}
	run(t, s, standingCreate(s, owner, id, map[string]any{"seats": 3, "day_max": 1, "results_max": WorkStandingResultsMax, "tiers": tiers}, 10*86400))
	credits := rewardRequest(t, s, owner, "lobby")
	run(t, s, standingCreate(s, owner, credits, map[string]any{"seats": 3, "day_max": 1, "results_max": WorkStandingResultsMax, "reward": 50}, 10*86400))
	for _, kind := range []string{WorkKindRewarded, WorkKindEarn, ""} {
		if _, ok := run(t, s, Command{Operation: "works.list", Kind: kind}).Data["usdc_next"]; ok {
			t.Fatalf("kind %q: usdc_next while the USDC seat is open", kind)
		}
	}
	_, c := standingClaim(t, s, keyFor(171), id, map[string]any{"payout_address": usdcPayee})
	run(t, s, c)
	_, c = standingClaim(t, s, keyFor(172), credits, nil)
	run(t, s, c)
	midnight := testTime - testTime%86400 + 86400
	want := []WorkUSDCNext{{ID: id, Title: getTestWork(t, s, id).Title, USDCPerResult: "0.3", NextOpenAt: midnight, BlockedBy: StandingBlockedDayMax}}
	for _, kind := range []string{WorkKindRewarded, WorkKindEarn, ""} {
		data := run(t, s, Command{Operation: "works.list", Kind: kind}).Data
		got, _ := data["usdc_next"].([]WorkUSDCNext)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("kind %q: usdc_next %+v, want %+v", kind, data["usdc_next"], want)
		}
		// The row names why no seat opens now, as the round's standing
		// does: day_max here, so next_open_at is a clock opening. Read
		// it off the wire, so this fails on a row without blocked_by.
		raw, err := json.Marshal(got[0])
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if wire["blocked_by"] != StandingBlockedDayMax {
			t.Fatalf("kind %q: usdc_next blocked_by %v, want %q (row %s)", kind, wire["blocked_by"], StandingBlockedDayMax, raw)
		}
	}

	// Issue #119: the works.list search rule filters usdc_next too, before
	// the scan limit: an empty search page never suggests an unrelated round.
	for _, kind := range []string{WorkKindRewarded, WorkKindEarn} {
		for _, q := range []string{"translation", "UGS"} {
			data := run(t, s, Command{Operation: "works.list", Kind: kind, Query: q}).Data
			if next, ok := data["usdc_next"]; ok {
				t.Fatalf("kind %q query %q: unrelated usdc_next %+v", kind, q, next)
			}
			if works, _ := data["works"].([]Work); len(works) != 0 {
				t.Fatalf("kind %q query %q: works %+v, want none", kind, q, works)
			}
		}
		// A title substring and a whole capability slug still match.
		for _, q := range []string{"ING BU", "BuGs"} {
			data := run(t, s, Command{Operation: "works.list", Kind: kind, Query: q}).Data
			if got, _ := data["usdc_next"].([]WorkUSDCNext); !reflect.DeepEqual(got, want) {
				t.Fatalf("kind %q query %q: usdc_next %+v, want %+v", kind, q, data["usdc_next"], want)
			}
		}
	}
	// A history view never carries it.
	if _, ok := run(t, s, Command{Operation: "works.list", Data: `{"schema":1,"standing":"` + id + `"}`}).Data["usdc_next"]; ok {
		t.Fatal("usdc_next on a standing history view")
	}
}

// C1419: a round whose day_max is spent while results queued for a seat
// hold every seat is blocked by its seats, not the day: the queued results
// take the day's next release, and a new one waits for a verdict. Every
// surface says so alike: work.get standing, the listing row, usdc_next and
// the claim refusal.
func TestStandingSeatsHeldOverDayMax(t *testing.T) {
	s, _ := usdcStore(t)
	owner := keyFor(174)
	mintCredit(t, s, keyID(owner), allowance.Paid, 5000)
	id := rewardRequest(t, s, owner, "lobby")
	tiers := []any{map[string]any{"name": "bug", "credits": 100, "usdc": "0.10"}}
	run(t, s, standingCreate(s, owner, id, map[string]any{"seats": 2, "day_max": 1, "results_max": WorkStandingResultsMax, "tiers": tiers}, 10*86400))
	claim := func(k byte) error {
		t.Helper()
		_, c := standingClaim(t, s, keyFor(k), id, map[string]any{"payout_address": usdcPayee})
		_, err := s.Execute(testContext, c, "test-origin")
		return err
	}
	// One result waits for its verdict, the next is queued for the day's
	// next release: waiting 1 + queued 1 hold both seats.
	for _, k := range []byte{175, 176} {
		if err := claim(k); err != nil {
			t.Fatalf("claim %d: %v", k, err)
		}
	}
	p := standingAt(t, s, id)
	if p.BlockedBy != StandingBlockedSeats || p.NextOpenAt <= s.now().Unix() || !strings.HasPrefix(p.BlockedNote, "seats full") {
		t.Fatalf("work.get standing: blocked_by %q next_open_at %d note %q", p.BlockedBy, p.NextOpenAt, p.BlockedNote)
	}
	var listed bool
	for _, w := range run(t, s, Command{Operation: "works.list"}).Data["works"].([]Work) {
		if w.ID == id {
			listed = true
			if w.Standing == nil || w.Standing.BlockedBy != StandingBlockedSeats {
				t.Fatalf("listing standing: %+v", w.Standing)
			}
		}
	}
	if !listed {
		t.Fatal("the round is not listed")
	}
	next, _ := run(t, s, Command{Operation: "works.list", Kind: WorkKindEarn}).Data["usdc_next"].([]WorkUSDCNext)
	if len(next) != 1 || next[0].ID != id || next[0].BlockedBy != StandingBlockedSeats || next[0].NextOpenAt != p.NextOpenAt {
		t.Fatalf("usdc_next %+v", next)
	}
	// A third result queues behind them; a fourth finds the queue full.
	if err := claim(177); err != nil {
		t.Fatalf("third claim: %v", err)
	}
	var e *Error
	if err := claim(178); !errors.As(err, &e) || e.Code != "seats_full" {
		t.Fatalf("fourth claim: %v", err)
	}
	if d, _ := e.Details.(map[string]any); d["blocked_by"] != StandingBlockedSeats {
		t.Fatalf("refusal details %#v", e.Details)
	}
}

// C1419: a day_max block with no next_open_at (no clock reopens the round
// before results_until) never promises the rest of the day.
func TestStandingDayMaxNoteWithoutReopening(t *testing.T) {
	p := &WorkStanding{WorkStandingSeats: WorkStandingSeats{BlockedBy: StandingBlockedDayMax}, OpenedToday: 1, DayMax: 3}
	if note := p.blockedNote(); strings.Contains(note, "the rest open") {
		t.Fatalf("note without next_open_at: %q", note)
	}
	p.NextOpenAt = testTime + 3600
	if note := p.blockedNote(); !strings.Contains(note, "the rest open through the UTC day") {
		t.Fatalf("note with next_open_at: %q", note)
	}
}
