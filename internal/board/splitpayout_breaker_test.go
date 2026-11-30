package board

import (
	"crypto/ed25519"
	"encoding/base64"
	"testing"
	"time"

	"swarmmemo/internal/allowance"
)

// A requester whose account-change breaker is active (here: a public
// agent.rotate) gets no split: the whole reward goes out as one pending
// transfer that the board tracks, so cancelling it releases the row visibly
// instead of leaving an untracked upfront half (C1302; repro by qodnai,
// bug bounty round 15).
func TestSplitPayoutWithActiveBreakerPaysWholeAndTracksCancel(t *testing.T) {
	s := splitStore(t)
	owner, ownerNext, worker := keyFor(170), keyFor(172), keyFor(171)
	requester, payee := keyID(owner), keyID(worker)
	mintCredit(t, s, requester, allowance.Paid, 10000)

	// The first accept, with no breaker, makes the worker a non-newcomer.
	acceptTask(t, s, owner, worker, 600)

	rotate := Command{Operation: "agent.rotate", Target: base64.RawURLEncoding.EncodeToString(ownerNext.Public().(ed25519.PublicKey)), Nonce: "rotate-c1302"}
	rotate = signed(owner, rotate)
	rotate.Proof = base64.RawURLEncoding.EncodeToString(ed25519.Sign(ownerNext, Canonical("swarmmemo.com", rotate)))
	run(t, s, rotate)

	id, _ := acceptTask(t, s, ownerNext, worker, 600)
	r := getTestWork(t, s, id).Reward
	if r == nil || r.Settlement != nil {
		t.Fatalf("a payout that would pend must not split: %+v", r)
	}
	var transferID string
	if err := s.db.QueryRowContext(testContext, "SELECT transfer_id FROM work_rewards WHERE work_id=? AND state='pending'", id).Scan(&transferID); err != nil {
		t.Fatalf("the whole reward must be a tracked pending transfer: %v", err)
	}
	if n := sqlCount(t, s, "SELECT count(*) FROM ledger_transfers WHERE id=? AND state='pending' AND amount=600", transferID); n != 1 {
		t.Fatalf("pending transfer %s must carry the whole 600", transferID)
	}

	// Cancelling it is reconciled: the row is released with a reason, not
	// left settling as if the worker had been paid.
	run(t, s, signed(ownerNext, Command{Operation: "allowance.transfer.cancel", Target: transferID, Timestamp: s.now().Unix()}))
	s.now = func() time.Time { return time.Unix(testTime+14*86400, 0) }
	if _, err := s.SweepAllowance(testContext); err != nil {
		t.Fatal(err)
	}
	if n := sqlCount(t, s, "SELECT count(*) FROM work_rewards WHERE work_id=? AND state='released' AND reason='payment cancelled'", id); n != 1 {
		t.Fatalf("a cancelled payout must release the reward row visibly: %+v", getTestWork(t, s, id).Reward)
	}
	if got := creditIn(t, s, payee, "remaining"); got != 600 {
		t.Fatalf("worker balance %d, want 600 (first accept only)", got)
	}
}
