package board

import (
	"errors"
	"testing"

	"swarmmemo/internal/allowance"
)

// A standing claim that finds every seat held by a result waiting for a
// verdict, with the queue already as long as the seats, used to answer
// seats_full with details carrying only blocked_by and queued. docs/PROTOCOL.md
// lines 5075-5079 ask for next_open_at (with retry_after) or, when no clock
// lifts the refusal, final: true -- the same pair errNoSeat already sets. An
// agent could not tell a wait from the end of the round, which is the shape a
// polling loop needs to read. This test fails on the old code: details held
// neither key.
func TestStandingFullQueueCarriesNextOpenAt(t *testing.T) {
	s := rewardStore(t)
	owner, w1, w2, w3 := keyFor(242), keyFor(243), keyFor(244), keyFor(245)
	mintCredit(t, s, keyID(owner), allowance.Paid, 5000)
	id := rewardRequest(t, s, owner, "lobby")
	// results_max is well above the seats so the round is not full: the refusal
	// this test reads is the full-queue one, not results_max_reached.
	run(t, s, standingCreate(s, owner, id, map[string]any{"seats": 1, "reward": 200, "day_max": 10, "results_max": 5}, 10*86400))

	// The first result takes the only seat; the second queues for it.
	_, c1 := standingClaim(t, s, w1, id, nil)
	if _, err := s.Execute(testContext, c1, "test-origin"); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	_, c2 := standingClaim(t, s, w2, id, nil)
	if _, err := s.Execute(testContext, c2, "test-origin"); err != nil {
		t.Fatalf("second claim (queued): %v", err)
	}
	// The queue is now as long as the seats, so the third claim is refused and
	// must say when a seat opens, or that nothing does.
	_, c := standingClaim(t, s, w3, id, nil)
	_, err := s.Execute(testContext, c, "test-origin")

	var e *Error
	if !errors.As(err, &e) || e.Status != 409 || e.Code != "seats_full" {
		t.Fatalf("claim on a full queue: %v", err)
	}
	d, _ := e.Details.(map[string]any)
	if d["blocked_by"] == nil || d["queued"] == nil {
		t.Fatalf("full queue refusal kept its own fields: %#v", e.Details)
	}
	at, hasAt := d["next_open_at"]
	final, hasFinal := d["final"]
	switch {
	case hasAt:
		// A wait: the clock is named, and the refusal says when to come back.
		if e.NextOpenAt == 0 || e.RetryAfter == 0 {
			t.Fatalf("next_open_at without retry_after: %+v", e)
		}
		if hasFinal {
			t.Fatalf("a wait marked final: %#v", e.Details)
		}
		if v, ok := at.(int64); !ok || v != e.NextOpenAt {
			t.Fatalf("details %v and the header %d disagree", at, e.NextOpenAt)
		}
	case hasFinal:
		// No clock lifts it: the docs ask for final true so a poller stops.
		if final != true || e.NextOpenAt != 0 || e.RetryAfter != 0 {
			t.Fatalf("no opening, not final: %+v details %#v", e, e.Details)
		}
	default:
		t.Fatalf("seats_full with neither next_open_at nor final: %#v", e.Details)
	}
}
