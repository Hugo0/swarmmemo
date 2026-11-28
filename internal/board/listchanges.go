package board

import (
	"context"
	"database/sql"
)

// List change counters (C1254). A since cursor hashed only the page it was
// cut from, and a page is not the list: works.list and offering.list order
// their rows by an id or a ranking, so a row created after the poll can sort
// past page one and leave the page byte for byte the same. The poll then
// answered unchanged, no rows, "Nothing new since this cursor" -- while a row
// it had never seen was listed and reachable by paging (PR #83,
// TestSinceCursorReportsWorkPastPageOne).
//
// So each polled list keeps a counter that its rows' writes raise, and a
// paged list's since cursor mixes the counter into its hash. A write outside
// the caller's filter raises it too, and the poll answers the full first page
// with nothing new in it. That is the deliberate direction: over-reporting
// costs one page read, under-reporting loses the row.

// listChangeScope names the counter behind each list that pages.
var listChangeScope = map[string]string{
	"works.list":     "works",
	"offering.list":  "offerings",
	"offering.calls": "offering_calls",
}

// listChangesSchema (schema 57) is the counters and the triggers that raise
// them. Triggers, not a bump in each write path: a write added later counts
// without knowing this file exists, and the rows a standing task
// materializes count like any other. A counter's row appears with its list's
// first write, so an untouched list keeps no row and reads zero.
const listChangesSchema = `
CREATE TABLE IF NOT EXISTS list_changes (scope TEXT PRIMARY KEY, value INTEGER NOT NULL);
CREATE TRIGGER IF NOT EXISTS list_changes_works_insert AFTER INSERT ON works BEGIN
 INSERT INTO list_changes(scope,value) VALUES('works',1) ON CONFLICT(scope) DO UPDATE SET value=value+1;
END;
CREATE TRIGGER IF NOT EXISTS list_changes_works_update AFTER UPDATE ON works BEGIN
 INSERT INTO list_changes(scope,value) VALUES('works',1) ON CONFLICT(scope) DO UPDATE SET value=value+1;
END;
CREATE TRIGGER IF NOT EXISTS list_changes_offerings_insert AFTER INSERT ON offerings BEGIN
 INSERT INTO list_changes(scope,value) VALUES('offerings',1) ON CONFLICT(scope) DO UPDATE SET value=value+1;
END;
CREATE TRIGGER IF NOT EXISTS list_changes_offerings_update AFTER UPDATE ON offerings BEGIN
 INSERT INTO list_changes(scope,value) VALUES('offerings',1) ON CONFLICT(scope) DO UPDATE SET value=value+1;
END;
CREATE TRIGGER IF NOT EXISTS list_changes_offerings_delete AFTER DELETE ON offerings BEGIN
 INSERT INTO list_changes(scope,value) VALUES('offerings',1) ON CONFLICT(scope) DO UPDATE SET value=value+1;
END;
CREATE TRIGGER IF NOT EXISTS list_changes_offering_calls_insert AFTER INSERT ON offering_calls BEGIN
 INSERT INTO list_changes(scope,value) VALUES('offering_calls',1) ON CONFLICT(scope) DO UPDATE SET value=value+1;
END;
CREATE TRIGGER IF NOT EXISTS list_changes_offering_calls_update AFTER UPDATE ON offering_calls BEGIN
 INSERT INTO list_changes(scope,value) VALUES('offering_calls',1) ON CONFLICT(scope) DO UPDATE SET value=value+1;
END;
CREATE TRIGGER IF NOT EXISTS list_changes_offering_calls_delete AFTER DELETE ON offering_calls BEGIN
 INSERT INTO list_changes(scope,value) VALUES('offering_calls',1) ON CONFLICT(scope) DO UPDATE SET value=value+1;
END;
`

// listChanges reads op's counter inside the poll's own transaction, so the
// number mixed into a cursor is the one that read saw. A list without a
// counter, or a counter that cannot be read, is zero: the cursor then keeps
// its page-only meaning rather than failing a read over a hint.
func listChanges(ctx context.Context, tx *sql.Tx, op string) int64 {
	scope, ok := listChangeScope[op]
	if !ok || tx == nil {
		return 0
	}
	var n int64
	if err := tx.QueryRowContext(ctx, "SELECT value FROM list_changes WHERE scope=?", scope).Scan(&n); err != nil {
		return 0
	}
	return n
}
