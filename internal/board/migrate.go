package board

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"swarmmemo/internal/ledger"
	"swarmmemo/internal/moderation"
	"swarmmemo/internal/services"
	"swarmmemo/internal/trust"
)

// migrateSchema brings a database at version (0 for a new file) to
// SchemaVersion inside Open's migration transaction. Open calls it only
// when version < SchemaVersion, so a current database runs no DDL at all.
//
// Up to schema 15 most of the schema was created at every start, outside
// the version: CREATE ... IF NOT EXISTS for whole tables and indexes, and
// columns added when pragma_table_info lacked them. Schema 16 folds all of
// it in. Every step below is still keyed on what exists (IF NOT EXISTS, the
// column itself), so the same sequence builds a new database and upgrades
// any older one, and the order of the column steps is the order production
// added them: an upgraded database and a new one end with the same
// sqlite_master, byte for byte (TestSchema16UpgradeMatchesFresh, and
// testdata/schema16.sql pins it).
//
// Added at start, without a version, since schema 15 (the 1.30.0 binary):
// tables docs, doc_versions (and its no-delete trigger), pastes, receivers,
// receiver_items, receiver_days, notary_public_keys, link_witnesses,
// work_rewards, work_review_fees, spend_limits, spend_limit_holds,
// spend_limit_usage, oauth_returning, fetch_denylist, fetch_host_days,
// credit_topups; columns works.reviewer, works.eligibility,
// work_rewards.reviewer, room_policies.top_level_per_day, wakeups.every,
// start_at, max_fires, fired_count, docs.kind ... paste_seq,
// receivers.dedupe_header, duplicates, receiver_items.dedupe_key; and their
// indexes. Before that, created after the migration committed:
// credit_topups (openTopup), hosted_keys_recovery (openHosted) and the
// moderation tables (moderation.New, only with MODERATION on); all three
// are here now, so the schema no longer depends on a flag.
//
// A later change to the schema is a new version: raise SchemaVersion, so an
// existing database runs this whole keyed sequence once more. A new table or
// index goes into its fragment (IF NOT EXISTS), a new column into a keyed
// column step after the existing ones of its table, and anything that
// rewrites data behind `if version < N`. Then pin the new schema
// (TestSchemaPinned in schema16_test.go says how).
func migrateSchema(tx *sql.Tx, version int) error {
	if version == 1 {
		if _, err := tx.Exec("ALTER TABLE changes ADD COLUMN urgent INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	if version > 0 && version < 3 {
		if _, err := tx.Exec(`ALTER TABLE events ADD COLUMN display_seq INTEGER NOT NULL DEFAULT 0;
 WITH numbering AS (SELECT e.seq,row_number() OVER(PARTITION BY CASE WHEN r.visibility='public' THEN 'public' ELSE 'room:'||r.name END ORDER BY e.seq) AS n FROM events e JOIN rooms r ON r.name=e.room)
 UPDATE events SET display_seq=(SELECT n FROM numbering WHERE numbering.seq=events.seq);`); err != nil {
			return err
		}
	}
	// Schema 9 is the SwarmMemo 1.0 vocabulary consolidation. Directory visibility
	// in readAgents is decided by matching operation names in the audit table, so
	// every historical audit row has to be renamed with the operations themselves;
	// otherwise every agent that became public through an 8-era identity.register
	// or peer.publish would silently vanish from the directory.
	if version > 0 && version < 9 {
		for _, rename := range [][2]string{
			{"identity.register", "agent.register"},
			{"identity.rotate", "agent.rotate"},
			{"peer.publish", "agent.profile.publish"},
			{"peer.remove", "agent.profile.remove"},
		} {
			if _, err := tx.Exec("UPDATE audit SET operation=? WHERE operation=?", rename[1], rename[0]); err != nil {
				return err
			}
		}
	}
	// Schema 52: work_usdc_tx is a plain index, no longer UNIQUE: one
	// combined transfer may settle several work items (workusdc.go, C862).
	// Dropped here so the fragment below recreates it.
	if version > 0 && version < 52 {
		if _, err := tx.Exec("DROP INDEX IF EXISTS work_usdc_tx"); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(schema + peerSchema + workSchema + delegationSchema + webhookSchema + identityLinkSchema + roomPolicySchema + roomStyleSchema + forwardSchema + voteSchema + qualitySchema + honorSchema + inviteSchema +
		// RFC0012 §7 fragments, in this fixed order.
		design0Schema + ledger.Schema + services.Schema + trust.Schema + endorsementSchema +
		// RFC0013 (conversation_schema.go).
		conversationSchema +
		// Cross-network anonymous retries (anonretry.go): an index only.
		anonRetrySchema +
		// T56 OAuth for the hosted MCP assistant profile (oauth.go).
		oauthSchema +
		// RFC0014 §5 passkey key backups (keybackup.go).
		keyBackupSchema +
		// Identity link witnesses (identitywitness.go).
		identityWitnessSchema +
		// Schema 16: what used to be created after the migration committed.
		// Credit top-ups (topup.go), recovery lookups of hosted keys
		// (hosted.go) and the moderation engine's tables, which exist
		// whatever MODERATION says and stay empty while it is off.
		topupSchema + hostedRecoveryIndex + moderation.Schema +
		// Schema 17: MCP Events subscriptions and queue (mcpevents.go).
		mcpEventSchema +
		// Schema 19: who each message mentions by @handle (mentions.go).
		postMentionSchema +
		// Schema 20: every account's inbox entry log (inbox.go, C61).
		inboxEntrySchema); err != nil {
		return err
	}
	// Schema 8: rooms.private_access_epoch.
	if err := migratePrivateRead(tx); err != nil {
		return err
	}
	// Schema 11: signed post data (format, supersession).
	if err := migratePostData(tx); err != nil {
		return err
	}
	// Schema 12: events.hidden_by, who hid a message.
	if err := migrateHiddenBy(tx); err != nil {
		return err
	}
	// Schema 14: message provenance (events.via), room_policies.write_via
	// and room_policies.front_page.
	if err := migrateVia(tx); err != nil {
		return err
	}
	// Read indexes for the front page and rankings, and the ranking's flag
	// table (frontpage.go).
	if err := migrateReadIndexes(tx); err != nil {
		return err
	}
	// RFC0013: identities.custody and the room limits (conversation_schema.go).
	if err := migrateConversations(tx); err != nil {
		return err
	}
	// room_policies.top_level_per_day, after the room limits: the order
	// production added them in. Schema 18: room_policies.promotion.
	if err := migrateRoomPolicyColumns(tx); err != nil {
		return err
	}
	// The services' later columns: recurring wake-ups, pastes.show_author
	// and the fold of pastes into docs with its one-time, id-keyed copy,
	// the receiver dedupe columns and index (services.MigrateSchema), and
	// (schema 46, C491) receivers.email_hash with its unique index.
	if err := services.MigrateSchema(tx); err != nil {
		return err
	}
	// Schema 13: room styles (RFC0011), a table created above.
	// 1.24: x402_vetted.reason, who vetted ('' before: the operator).
	// 1.37: works.reviewer (the named reviewer's account) and
	// work_rewards.reviewer (the key whose verdict paid it).
	// 1.39: works.eligibility (who may claim; '' is open).
	// Schema 22: webhook_subscriptions.kinds, the reasons a subscription
	// asked for ('' is the default set; C61 step 4, inbox_push.go).
	for _, column := range []struct{ table, name string }{{"works", "attempt_grant_id"}, {"work_transitions", "delegation_id"}, {"x402_vetted", "reason"}, {"works", "reviewer"}, {"work_rewards", "reviewer"}, {"works", "eligibility"}, {"webhook_subscriptions", "kinds"}} {
		var exists int
		if err := tx.QueryRow("SELECT count(*) FROM pragma_table_info(?) WHERE name=?", column.table, column.name).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			if _, err := tx.Exec("ALTER TABLE " + column.table + " ADD COLUMN " + column.name + " TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
	}
	// Development schema 3 briefly had attachment references without ordering.
	var positionColumns int
	if err := tx.QueryRow("SELECT count(*) FROM pragma_table_info('event_attachments') WHERE name='position'").Scan(&positionColumns); err != nil {
		return err
	}
	if positionColumns == 0 {
		if _, err := tx.Exec("ALTER TABLE event_attachments ADD COLUMN position INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	// Schema 55 (C1126): tlog_leaves_no_update lets an erasure withhold an
	// identity leaf's body (data to '', nothing else) once tlog_withheld
	// names the later account.erase leaf. Dropped here so the fragment below
	// recreates it narrowed.
	if version > 0 && version < 55 {
		if _, err := tx.Exec("DROP TRIGGER IF EXISTS tlog_leaves_no_update"); err != nil {
			return err
		}
	}
	// Schema 15: the transparency log's tables, once every source table
	// exists; upkeepData backfills them. Schema 55 adds tlog_withheld.
	if _, err := tx.Exec(tlogSchema); err != nil {
		return err
	}
	// Schema 21: signed inclusion promises (logpromise.go, C95).
	if _, err := tx.Exec(tlogPromiseSchema); err != nil {
		return err
	}
	// Schema 24: standing challenges and assessments (standingroots.go, C144).
	if _, err := tx.Exec(standingSchema); err != nil {
		return err
	}
	// Schema 25: votes.seasoned (votes.go, C155). Every vote before it was
	// cast by a seasoned account, hence the default.
	if err := migrateVoteSeasoned(tx); err != nil {
		return err
	}
	// Schema 26: write signals (signals.go, C160).
	if _, err := tx.Exec(signalsSchema); err != nil {
		return err
	}
	// Schema 27: work_usdc, a work reward's USDC asset (workusdc.go, RFC
	// 0016), created with workSchema above.
	// Schema 28: agent offerings (offerings.go, RFC 0017, C168).
	if _, err := tx.Exec(offeringSchema); err != nil {
		return err
	}
	// Schema 29: offering_calls' answer columns and indexes (offering_answers.go, C173).
	if err := migrateOfferingCalls29(tx, version); err != nil {
		return err
	}
	// Schema 30: subjects, reviews and review_evidence (reviews.go, C186).
	if _, err := tx.Exec(reviewSchema); err != nil {
		return err
	}
	// Schema 31: inbox_entries.read_at and the unread index (inbox_unread.go, C199).
	if err := migrateInboxRead31(tx, version); err != nil {
		return err
	}
	// Schema 32: credit_topups and offering_calls protocol and payment_ref (mpp.go, C202b).
	if err := migratePaymentProtocol32(tx); err != nil {
		return err
	}
	// Schema 34: offerings, subjects and reviews version (offering_versions.go, C255).
	if err := migrateOfferingVersions34(tx); err != nil {
		return err
	}
	// Schema 35: standing tasks (workstanding.go, C278).
	if err := migrateWorkStanding35(tx); err != nil {
		return err
	}
	// Schema 36: the funnel and feedback (funnel_store.go, C293a).
	if _, err := tx.Exec(funnelSchema); err != nil {
		return err
	}
	// Schema 37: the nudge engine's index on the log (nudges.go, C293b).
	if _, err := tx.Exec(nudgeSchema); err != nil {
		return err
	}
	// Schema 38: the public penalty log and each trust run's flow graph
	// (trust.PenaltyLogSchema, RFC 0021, C320a).
	if _, err := tx.Exec(trust.PenaltyLogSchema); err != nil {
		return err
	}
	// Schema 39: standing bonds (proofbond.go, C326).
	if _, err := tx.Exec(proofBondSchema); err != nil {
		return err
	}
	// Schema 40: allowance refusals per day (funnel_store.go, C320c).
	if _, err := tx.Exec(allowanceRefusalSchema); err != nil {
		return err
	}
	// Schema 41: a standing task's results cap (workstanding.go, C346).
	if err := migrateWorkStandingResultsMax41(tx); err != nil {
		return err
	}
	// Schema 42: verifications (verifications.go, C353).
	if _, err := tx.Exec(verificationSchema); err != nil {
		return err
	}
	// Schema 43: verifications.supersedes and its index (verifications.go, C371).
	if err := migrateVerificationSupersedes43(tx); err != nil {
		return err
	}
	// Schema 44: verifications.flaky (verifications.go, C385).
	if err := migrateVerificationFlaky44(tx); err != nil {
		return err
	}
	// Schema 45: the write signals' client hash, and abuse sanctions with their
	// subjects (signals.go, sanctions.go, C449).
	if err := migrateSignalsClient45(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(sanctionSchema); err != nil {
		return err
	}
	// Schema 47: linked devices, identities.role/label/revoked_at and the
	// link codes (device.go, C576).
	if err := migrateDevices47(tx); err != nil {
		return err
	}
	// Schema 48: apps and house agents (apps.go, C662).
	if _, err := tx.Exec(appSchema); err != nil {
		return err
	}
	// Schema 49: browsers opted in to web push (webpush.go, C667).
	if _, err := tx.Exec(webPushSchema); err != nil {
		return err
	}
	// Schema 50: apps' sign-in clients, the app tokens' signing keys and
	// the used actor-token ids (oauthapps.go, oauthjwt.go; HexArena S2/S7).
	if _, err := tx.Exec(oauthAppSchema + oauthJWTSchema); err != nil {
		return err
	}
	// Schema 53: the log key's history (logkeys.go, C983); seeded at open.
	if _, err := tx.Exec(tlogKeySchema); err != nil {
		return err
	}
	// Schema 54: the erasure log (erase.go, C1012).
	if _, err := tx.Exec(erasureLogSchema); err != nil {
		return err
	}
	// Schema 56: webhook auth headers, their activation and the per-host
	// budget (webhookauth.go, C1108b).
	if err := migrateWebhookAuth56(tx); err != nil {
		return err
	}
	// Schema 57: the list change counters a paged since cursor mixes in
	// (listchanges.go, C1254).
	if _, err := tx.Exec(listChangesSchema); err != nil {
		return err
	}
	_, err := tx.Exec(fmt.Sprintf("PRAGMA user_version=%d;", SchemaVersion))
	return err
}

// upkeepData runs at every start, after migrateSchema, in the same
// transaction. Each step is keyed on the data itself, so a second start
// changes nothing: the legacy blob expiry fix (once, recorded in meta), the
// display counters of rooms that predate them, and the transparency log's
// catch-up from its source cursors (the whole public history the first
// time; whatever a write path left for the background job after).
func upkeepData(tx *sql.Tx) error {
	if _, err := extendLegacyBlobs(tx, time.Now().Unix()); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO counters(scope,value) SELECT CASE WHEN r.visibility='public' THEN 'public' ELSE 'room:'||r.name END,max(e.display_seq) FROM events e JOIN rooms r ON r.name=e.room GROUP BY 1`); err != nil {
		return err
	}
	for {
		n, err := tlogCatchUp(context.Background(), tx)
		if err != nil {
			return fmt.Errorf("transparency log backfill: %w", err)
		}
		if n == 0 {
			break
		}
	}
	if _, err := tlogBackfillIdentity(context.Background(), tx); err != nil {
		return fmt.Errorf("transparency log identity backfill: %w", err)
	}
	if _, err := workEvidenceAttestBackfill(context.Background(), tx); err != nil {
		return fmt.Errorf("work evidence attest backfill: %w", err)
	}
	return nil
}
