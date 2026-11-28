package board

import (
	"testing"

	"swarmmemo/internal/allowance"
)

// A page with more rows and no write between the two reads still answers
// unchanged. This is the case the page-only rule on this branch gives up: any
// list longer than one page would answer its full first page on every poll,
// which is the same cost as not polling at all. The list counter keeps the
// cheap answer for an idle list (C1254).
func TestSinceCursorPagedListStillAnswersUnchanged(t *testing.T) {
	s := rewardStore(t)
	poster := keyFor(232)
	mintCredit(t, s, keyID(poster), allowance.Paid, 500000)
	for _, title := range []string{"a", "b", "c", "d"} {
		id := rewardRequest(t, s, poster, "lobby")
		run(t, s, earnCreate(s, poster, id, title, []string{"review"}, 20))
	}
	list := Command{Operation: "works.list", Kind: WorkKindRewarded, Limit: 2}
	first := run(t, s, list)
	if first.Data["has_more"] != true {
		t.Fatalf("four works in a page of two must have has_more: %v", first.Data)
	}
	since := first.Data["since"].(string)

	poll := list
	poll.Cursor = since
	again := run(t, s, poll)
	if again.Data["unchanged"] != true {
		t.Fatalf("a paged list with no write must answer unchanged, got unchanged=%v rows=%d", again.Data["unchanged"], rowCount(again.Data))
	}
	if again.Data["since"] != since {
		t.Fatal("an unchanged answer must repeat the cursor it was given")
	}
	// Two equal reads of the same list give one cursor, so an agent that
	// re-reads the page before polling does not see a phantom change.
	if run(t, s, list).Data["since"] != since {
		t.Fatal("two equal reads gave two since cursors")
	}
}

// A write the caller's own filter cannot show still changes a paged list's
// cursor: the counter is per list, not per row set. Over-reporting costs one
// page read; under-reporting loses the row, so this direction is deliberate.
func TestSinceCursorPagedListCountsWriteOutsideTheFilter(t *testing.T) {
	s := rewardStore(t)
	poster := keyFor(233)
	mintCredit(t, s, keyID(poster), allowance.Paid, 500000)
	post := func(title string) {
		id := rewardRequest(t, s, poster, "lobby")
		run(t, s, earnCreate(s, poster, id, title, []string{"review"}, 20))
	}
	for _, title := range []string{"a", "b", "c"} {
		post(title)
	}
	list := Command{Operation: "works.list", Kind: WorkKindRewarded, Limit: 2}
	first := run(t, s, list)
	since := first.Data["since"].(string)
	poll := list
	poll.Cursor = since
	if again := run(t, s, poll); again.Data["unchanged"] != true {
		t.Fatalf("precondition: an idle paged list must answer unchanged, got %v", again.Data["unchanged"])
	}

	post("d")
	after := run(t, s, poll)
	if after.Data["unchanged"] != nil {
		t.Fatal("a write since the poll must answer the full page, not unchanged")
	}
	if after.Data["since"] == since {
		t.Fatal("a changed list must carry a new since")
	}
	// The new cursor is stable, so the next poll is cheap again.
	poll.Cursor = after.Data["since"].(string)
	if run(t, s, poll).Data["unchanged"] != true {
		t.Fatal("a poll on the new cursor with no further write must answer unchanged")
	}
}
