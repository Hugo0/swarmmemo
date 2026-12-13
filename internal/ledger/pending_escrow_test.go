package ledger

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"swarmmemo/internal/allowance"
)

// The pending-transfer bound (TransfersPendingMax) on the real ledger and
// SQLite: work-reward payments (an escrow's) wait out the breaker's delay
// like any transfer but are not counted against it, so a requester can pay
// more than eight accepted works while its breaker is on; ordinary
// transfers stay bounded at eight, and the refusal names that bound.

func (h *harness) creditTransfer(from allowance.Subject, to string, amount int64, key string) (Transfer, error) {
	return h.creditTransferLasting(from, to, amount, false, key)
}

func (h *harness) creditTransferLasting(from allowance.Subject, to string, amount int64, lasting bool, key string) (Transfer, error) {
	var t Transfer
	err := h.do(func(q *sql.Tx) error {
		var err error
		t, err = h.l.Transfer(ctx, q, from, to, allowance.Credit, amount, lasting, key, h.now)
		return err
	})
	return t, err
}

// TestLastingTransferMovesOnlyCreditThatOutlastsTheDay (C819): by default a
// transfer drains free daily credit first, which expires at midnight in the
// recipient's hands too; with lasting only lots that outlive the current UTC
// day move, and too few of them is not_transferable.
func TestLastingTransferMovesOnlyCreditThatOutlastsTheDay(t *testing.T) {
	h := newHarness(t, escrowParams())
	alice := signedSubject("alice")
	h.mintCredit("alice", allowance.Granted, 300)
	tr, err := h.creditTransfer(alice, "bob", 2, "plain")
	if err != nil || tr.ByBucket[allowance.Free] != 2 || tr.ExpiresAt == 0 || tr.ExpiresAt > (h.now/86400+1)*86400 {
		t.Fatalf("the default moves free credit first and says when it expires: %+v %v", tr, err)
	}
	if tr, err = h.creditTransferLasting(alice, "carol", 200, true, "lasting"); err != nil || tr.ByBucket[allowance.Granted] != 200 || len(tr.ByBucket) != 1 || tr.ExpiresAt != 0 {
		t.Fatalf("lasting moves only granted credit: %+v %v", tr, err)
	}
	if n := h.count("SELECT count(*) FROM ledger_lots WHERE account='carol' AND (bucket='free' OR expires_at<>0)"); n != 0 {
		t.Fatalf("carol got %d lots that expire", n)
	}
	if got := h.creditOf("carol", "granted"); got != 200 {
		t.Fatalf("carol holds %d granted", got)
	}
	// 100 granted left plus free credit (less the 3 fee): enough in all,
	// too few that last.
	free := h.creditOf("alice", "free")
	if free < 5 {
		t.Fatalf("alice has %d free credit left", free)
	}
	if _, err = h.creditTransferLasting(alice, "carol", 100+free-3, true, "too-much"); code(err) != "not_transferable" {
		t.Fatalf("free never counts toward lasting: %v", err)
	}
	checkInvariants(t, h.db, h.p)
}

func TestEscrowPaymentsSkipThePendingTransferBound(t *testing.T) {
	p := escrowParams()
	h := newHarness(t, p)
	alice := signedSubject("alice")
	h.mintCredit("alice", allowance.Paid, 5000)
	until := h.now + 7*86400
	const works = 12
	holds := make([]Hold, works)
	for i := range holds {
		var err error
		if holds[i], err = h.escrow(alice, 100, fmt.Sprint("w", i), until); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.do(func(q *sql.Tx) error { return h.l.TripBreaker(ctx, q, "alice", "agent.rotate", "old-key", h.now) }); err != nil {
		t.Fatal(err)
	}
	var paid []Transfer
	for i, hold := range holds {
		tr, err := h.escrowPay(hold.ID, fmt.Sprint("worker", i))
		if err != nil || tr.State != "pending" || tr.ExecuteAt != h.now+p.TransferDelay {
			t.Fatalf("payment %d with the breaker on: %+v %v", i+1, tr, err)
		}
		paid = append(paid, tr)
	}

	// Ordinary transfers: eight pending at once, whatever escrow payments
	// wait beside them; the ninth is refused with the bound and the wait.
	for i := 0; i < TransfersPendingMax; i++ {
		tr, err := h.creditTransfer(alice, fmt.Sprint("friend", i), 10, fmt.Sprint("t", i))
		if err != nil || tr.State != "pending" {
			t.Fatalf("transfer %d: %+v %v", i+1, tr, err)
		}
		paid = append(paid, tr)
	}
	h.now += 3600
	_, err := h.creditTransfer(alice, "friend9", 10, "t9")
	var e *allowance.Err
	if !errors.As(err, &e) || e.Code != "hold_limit" {
		t.Fatalf("the ninth pending transfer: %v", err)
	}
	if want := int(p.TransferDelay - 3600); e.RetryAfter != want || e.NextOpenAt != h.now+int64(want) {
		t.Fatalf("retry_after %d, want %d (until the first executes)", e.RetryAfter, want)
	}
	for _, part := range []string{"8 transfers pending", "transfers_pending", "each waits 48 h", "about 47 h", "allowance.transfer.cancel"} {
		if !strings.Contains(e.Message, part) {
			t.Fatalf("the refusal %q lacks %q", e.Message, part)
		}
	}
	if strings.Contains(e.Message, "calls") {
		t.Fatalf("the refusal speaks of calls: %q", e.Message)
	}

	// After the delay the sweeper executes every one of them.
	h.now += p.TransferDelay
	h.sweep()
	for _, tr := range paid {
		if got, err := h.l.GetTransfer(ctx, h.db, tr.ID); err != nil || got.State != "done" {
			t.Fatalf("after the delay %s: %+v %v", tr.ID, got, err)
		}
	}
	for i := 0; i < works; i++ {
		if got := h.creditOf(fmt.Sprint("worker", i), "paid"); got != 100 {
			t.Fatalf("worker%d received %d", i, got)
		}
	}
	if n := h.count("SELECT count(*) FROM ledger_entries WHERE kind='transfer_in' AND op='work_reward'"); n != works {
		t.Fatalf("%d work_reward payment lines", n)
	}
	checkInvariants(t, h.db, h.p)
}

func TestApproxDuration(t *testing.T) {
	for in, want := range map[int64]string{1: "1 min", 60: "1 min", 61: "2 min", 3599: "60 min", 3600: "1 h", 5400: "2 h", 172800: "48 h"} {
		if got := approxDuration(in); got != want {
			t.Errorf("approxDuration(%d) = %q, want %q", in, got, want)
		}
	}
}

// TestFrozenEscrowPayKeepsTheBreakerDelay (C1393): a payout made pending by
// an account-change breaker waits out TransferDelay even when it is paid
// while transfers are frozen, so a rotated-away key can still cancel it, and
// lifting the freeze does not execute it early. A freeze alone only defers
// the payout: due at once, it executes on the first sweep after the freeze
// lifts, and there is no cancel window to keep.
func TestFrozenEscrowPayKeepsTheBreakerDelay(t *testing.T) {
	p := escrowParams()
	h := newHarness(t, p)
	alice, carol := signedSubject("alice"), signedSubject("carol")
	h.mintCredit("alice", allowance.Paid, 500)
	h.mintCredit("carol", allowance.Paid, 500)
	until := h.now + 7*86400
	var holds []Hold
	for _, e := range []struct {
		s   allowance.Subject
		key string
	}{{alice, "a1"}, {alice, "a2"}, {carol, "c1"}} {
		hold, err := h.escrow(e.s, 100, e.key, until)
		if err != nil {
			t.Fatal(err)
		}
		holds = append(holds, hold)
	}
	if err := h.do(func(q *sql.Tx) error { return h.l.TripBreaker(ctx, q, "alice", "agent.rotate", "old-key", h.now) }); err != nil {
		t.Fatal(err)
	}
	h.levers.lv.FreezeTransfers = true
	paidAt := h.now
	var paid []Transfer
	for i, hold := range holds {
		tr, err := h.escrowPay(hold.ID, fmt.Sprint("worker", i))
		if err != nil || tr.State != "pending" {
			t.Fatalf("payment %d while frozen: %+v %v", i, tr, err)
		}
		paid = append(paid, tr)
	}
	cancel := func(id, by string, now int64) (Transfer, error) {
		var tr Transfer
		err := h.do(func(q *sql.Tx) error {
			var err error
			tr, err = h.l.CancelTransfer(ctx, q, id, by, now)
			return err
		})
		return tr, err
	}
	may := func(id string, now int64) bool {
		ok, err := h.l.RotatedKeyMayCancel(ctx, h.db, id, "old-key", now)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	// Breaker and freeze: the full delay, on the transfer and on its hold.
	for _, tr := range paid[:2] {
		if tr.ExecuteAt != paidAt+p.TransferDelay {
			t.Fatalf("a breaker-held payout paid while frozen executes at %d, want %d", tr.ExecuteAt, paidAt+p.TransferDelay)
		}
		if got := h.count("SELECT expires_at FROM ledger_holds WHERE id=(SELECT hold_id FROM ledger_transfers WHERE id=?)", tr.ID); got != paidAt+p.TransferDelay {
			t.Fatalf("its hold ends at %d", got)
		}
	}
	h.now += 60
	if !may(paid[0].ID, h.now) {
		t.Fatal("the rotated-away key cannot cancel a payout paid while frozen")
	}
	if tr, err := cancel(paid[0].ID, "old-key", h.now); err != nil || tr.State != "cancelled" {
		t.Fatalf("cancel while frozen: %+v %v", tr, err)
	}
	if got := h.creditOf("alice", "paid"); got < 400 {
		t.Fatalf("the cancel did not return alice's units: %d paid left", got)
	}

	// Freeze only: due at once, nothing to cancel, and held while frozen.
	if paid[2].ExecuteAt != paidAt {
		t.Fatalf("a freeze-only payout executes at %d, want %d", paid[2].ExecuteAt, paidAt)
	}
	if may(paid[2].ID, h.now) {
		t.Fatal("a rotated key may cancel a payout no breaker held")
	}
	if _, err := cancel(paid[2].ID, "carol", h.now); code(err) != "transfer_due" {
		t.Fatalf("cancelling a freeze-only payout: %v", err)
	}
	h.sweep()
	for _, tr := range paid[1:] {
		if got, err := h.l.GetTransfer(ctx, h.db, tr.ID); err != nil || got.State != "pending" {
			t.Fatalf("swept while frozen %s: %+v %v", tr.ID, got, err)
		}
	}

	// The freeze lifts: the freeze-only payout executes on the next sweep,
	// the breaker-held one keeps waiting out its delay.
	h.levers.lv.FreezeTransfers = false
	h.now++
	h.sweep()
	if got, err := h.l.GetTransfer(ctx, h.db, paid[1].ID); err != nil || got.State != "pending" {
		t.Fatalf("the breaker-held payout after the freeze lifts: %+v %v", got, err)
	}
	if got, err := h.l.GetTransfer(ctx, h.db, paid[2].ID); err != nil || got.State != "done" {
		t.Fatalf("the freeze-only payout after the freeze lifts: %+v %v", got, err)
	}
	if got := h.creditOf("worker1", "paid"); got != 0 {
		t.Fatalf("worker1 was paid %d before the delay", got)
	}
	if got := h.creditOf("worker2", "paid"); got != 100 {
		t.Fatalf("worker2 received %d", got)
	}
	h.now = paidAt + p.TransferDelay
	h.sweep()
	if got, err := h.l.GetTransfer(ctx, h.db, paid[1].ID); err != nil || got.State != "done" {
		t.Fatalf("the breaker-held payout after the delay: %+v %v", got, err)
	}
	if got := h.creditOf("worker1", "paid"); got != 100 {
		t.Fatalf("worker1 received %d", got)
	}
	if got, err := h.l.GetTransfer(ctx, h.db, paid[0].ID); err != nil || got.State != "cancelled" {
		t.Fatalf("the cancelled payout: %+v %v", got, err)
	}
	checkInvariants(t, h.db, h.p)
}
