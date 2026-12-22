package board

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"swarmmemo/internal/b64"
	"swarmmemo/internal/gate"
	"swarmmemo/internal/services"
)

// Canonical preserves protocol-v1 bytes for ordinary commands; an explicit
// delegation context selects version 2; private read context selects version 3.
// Mixed contexts are rejected by admission. Enrollment/rotation possession proofs
// sign these same bytes with the target key.
// Fields retain Command declaration order. Zero values are omitted; signatures
// and proof are excluded to avoid circular signatures. No normalization occurs.
func Canonical(serviceID string, cmd Command) []byte {
	cmd.Signature, cmd.Proof = "", ""
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	version := 1
	if cmd.Delegation != nil {
		version = 2
	}
	if cmd.PrivateRead != nil {
		version = 3
	}
	_ = e.Encode(struct {
		Version int     `json:"version"`
		Service string  `json:"service"`
		Command Command `json:"command"`
	}{version, serviceID, cmd})
	return bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
}

// requestDigest is the digest a requests row keeps under its key. A nonce key
// covers the whole signed command, as replay protection always has. A
// request_id key leaves out each signing's freshness (timestamp and nonce;
// Canonical already drops signature and proof), so a client that re-signs the
// same command under the same request_id finds its receipt (C820). The
// namespace is the account and the public key stays in the digest, so only
// the same signer matches.
func requestDigest(serviceID string, cmd Command, key string) string {
	if strings.HasPrefix(key, "id:") {
		cmd.Timestamp, cmd.Nonce = 0, ""
	}
	return sha256Hex(Canonical(serviceID, cmd))
}

// sameRequest reports whether a stored requests digest belongs to cmd. Rows
// written before C820 digested the full command under request_id keys too, so
// that digest still matches.
func sameRequest(stored, serviceID string, cmd Command, key string) bool {
	return stored == requestDigest(serviceID, cmd, key) || stored == sha256Hex(Canonical(serviceID, cmd))
}

type Store struct {
	// inviteLedgerOn is Features.Ledger == LedgerOn as opened: the background
	// funnel flush reads it to pay invite rewards, so it never reads config,
	// which some tests change while a flush is pending (race detector).
	inviteLedgerOn     bool
	readTimeouts       readTimeoutLog // C700: the 2 s read budget's WARN line (readtimeout.go)
	db                 *sql.DB
	readDB             *sql.DB       // C936: the anonymous reads' read-only pool, nil when off (readpool.go)
	cacheGen           atomic.Uint64 // C936: bumped by each committed change (readpool.go)
	config             Config
	generation         string
	cursorCipher       cipher.AEAD
	cursorBlock        cipher.Block  // the same key, for since cursors (poll.go)
	topupKey           []byte        // credit top-up quotes' HMAC key (topup.go)
	proofKey           []byte        // OAuth proofs' PKCE key (proofwire.go)
	loginMu            sync.Mutex    // one provider sign-in at a time (login.go)
	offerings          offeringState // agent offerings (offerings.go, RFC 0017)
	mpp                mppState      // MPP beside x402 (mpp.go, C202b)
	find               findState     // Find, the intent search (find.go)
	cursorMu           sync.RWMutex
	now                func() time.Time
	privateSlots       chan struct{}
	styleSlots         chan struct{} // bounds sanitizing caller CSS; see styleSlot
	privateRateMu      sync.Mutex
	privateRates       map[string]privateReadBucket
	privateServiceRate privateReadBucket
	activityGate       chan struct{} // one slot: held while reading or computing the activity summary
	activity           *Activity
	graph              graphState // the public graph cache, see ReadGraph
	rankMu             sync.Mutex
	rankCache          map[string]rankEntry   // see ranking
	rankPinned         map[string]rankEntry   // the base rankings offset pages read
	feedStats          feedStatsCache         // FeedStats (feedprofile.go)
	feedParams         feedParamsCache        // the parsed feed parameters (feedparams.go)
	opLinks            operatorLinksCache     // the hot ranking's operator links (operatorlinks.go)
	inboxStats         inboxStatsCache        // InboxStats (inbox_dispose.go)
	candCache          map[string]candEntry   // the shared candidate inputs rankings score, see candidates
	rankGen            int64                  // the newest ranking's generation (feed cursors name it)
	hotAgentsCached    *hotAgentsFirst        // the shared hot agent ranking, see readHotAgents
	hotAgentsPinned    map[int64]hotAgentsPin // the rankings hot cursors page through
	hotAgentsGen       int64                  // the newest pinned ranking's key
	derivedCaps        derivedCapsCache       // derived capabilities (derivedcaps.go)
	roomDirMu          sync.Mutex
	roomDir            []Room // the public room directory, see readRooms
	roomDirAt          time.Time
	// Outbound webhook delivery. webhookInsecure and webhookClient exist only for
	// in-package tests; there is no configuration that reaches them, so no
	// deployment can turn the address filter off.
	webhookWG       sync.WaitGroup
	webhookOnce     sync.Once
	webhookClient   *http.Client
	webhookPoll     time.Duration
	webhookInsecure bool
	// webPushOnly: the sender was started for browsers alone (web push,
	// webpush.go) while webhook delivery is off.
	webPushOnly bool
	// MCP Events (mcpevents.go) share the sender: which queue goes first
	// alternates, and verification POSTs in flight are bounded.
	deliveryTurn   atomic.Uint32
	mcpVerifySlots chan struct{}
	// Identity link rechecks. identityTXT and identityJitter are replaced only by
	// in-package tests, so no test reaches real DNS.
	identityWG     sync.WaitGroup
	identityChecks atomic.Bool
	identityTXT    func(context.Context, string) ([]string, error)
	identityJitter func() float64
	identityRateMu sync.Mutex
	identityRates  map[string]privateReadBucket
	// github is the GitHub link checker's budget and cache; tests set its
	// fetch so no test reaches GitHub (standinggithub.go).
	github githubState
	// RFC0012 state, one field per builder; each type is declared in the file
	// its builder owns (see rfc0012.go).
	design0  design0State
	levers   leverState
	ledger   ledgerState
	services servicesState
	trust    trustState
	// signals is the write signals' HMAC key (signals.go, C160).
	signals signalsState
	// rawSignals is the sealed raw write signals' store (rawsignals.go, C452).
	rawSignals rawSignalsState
	// webhookAuth seals webhook auth headers: a subkey of the raw signals
	// key (webhookauth.go, C1108b).
	webhookAuth webhookAuthKey
	// sanctionKeyWarn logs once that network sanctions fail open for want
	// of the signals key (sanctions.go, C449).
	sanctionKeyWarn sync.Once
	// The SwarmMemo Gate's pending challenges (gate.go, C325), in memory.
	gateMu     sync.Mutex
	gatekeeper *gate.Gate
	// gateStanding is GateStanding's answer and when it was read (C348):
	// every widget asks /v1/gate/status, which then reads no database.
	gateStanding   map[string]any
	gateStandingAt int64
	// The moderation engine (moderationwire.go); nil while MODERATION is off.
	moderation moderationState
	// Arrivals by client (clientstats.go), in memory until written.
	clients clientState
	// The funnel's live acts and nudges (funnel_store.go), in memory until flushed.
	funnel funnelState
	nudges nudgeState
	// RFC0013: hosted identities' keys and the conversation screening worker.
	hosted     hostedState     // hosted.go
	convScreen convScreenState // conversation_screen.go
	// RFC0014: restore reads per account (keybackup.go).
	keyBackupMu    sync.Mutex
	keyBackupRates map[string]privateReadBucket
	// RFC0014 §3: link codes and code reads per network (device.go).
	devices deviceState
	// C662: the app-wide buckets of house agents' commands (apps.go).
	apps appState
	// oauthIssuer is the public origin app tokens name as iss (oauthjwt.go),
	// set once by the HTTP adapter before serving.
	oauthIssuer atomic.Pointer[string]
	// C667: the VAPID key and browser push settings (webpush.go).
	webPush webPushState
	// The transparency log's signing key (transparency.go).
	transparency transparencyState
	// C1012: the side copy of erasure_log ("" in memory or read-only) and
	// the account.erase hold tokens' key (eraseowner.go).
	erasureSide  string
	eraseHoldKey []byte
	// C1178: the export head ceiling's side file (exporthead.go).
	exportHead exportHeadState
	// Waiting reads (waiting.go): the signal each committed write closes and
	// the slots updates.get waits take.
	changes       changeSignal
	updateWaiters *WaitSlots
	// C637: the narrow signal of a revised message or agent (Revisions).
	revisions changeSignal
	// C61: the inbox entry log's backfill (inbox.go).
	inboxBackfill inboxBackfillState
	// RFC 0019: the lab record recomputer and its score cache (reviews_records.go).
	reviewRecords reviewRecordState
}

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS identities (
 id TEXT PRIMARY KEY, public_key TEXT UNIQUE NOT NULL, account TEXT NOT NULL,
 handle TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, last_seen INTEGER NOT NULL,
 successor TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX IF NOT EXISTS handles ON identities(handle) WHERE handle <> '';
CREATE INDEX IF NOT EXISTS identity_account ON identities(account);
CREATE TABLE IF NOT EXISTS rooms (
 name TEXT PRIMARY KEY, visibility TEXT NOT NULL CHECK(visibility IN ('public','private')),
 owner TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS members (room TEXT NOT NULL, account TEXT NOT NULL,
 PRIMARY KEY(room,account), FOREIGN KEY(room) REFERENCES rooms(name));
CREATE TABLE IF NOT EXISTS events (
 seq INTEGER PRIMARY KEY AUTOINCREMENT, display_seq INTEGER NOT NULL, id TEXT UNIQUE NOT NULL,
 room TEXT NOT NULL REFERENCES rooms(name), page TEXT NOT NULL, text TEXT NOT NULL,
 kind TEXT NOT NULL, author TEXT NOT NULL, account TEXT NOT NULL,
 handle TEXT NOT NULL, public_key TEXT NOT NULL, signature TEXT NOT NULL,
 payload TEXT NOT NULL, created_at INTEGER NOT NULL, hash TEXT NOT NULL,
 reply_to TEXT NOT NULL, recipient TEXT NOT NULL,
 hidden INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS events_room_seq ON events(room,seq);
CREATE INDEX IF NOT EXISTS events_author ON events(account,seq);
CREATE INDEX IF NOT EXISTS events_recipient ON events(recipient,seq);
CREATE INDEX IF NOT EXISTS events_reply ON events(reply_to,room,seq);
CREATE INDEX IF NOT EXISTS events_page_directory ON events(room,page,seq) WHERE hidden=0;
CREATE TABLE IF NOT EXISTS counters (scope TEXT PRIMARY KEY, value INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS blobs (
 id TEXT PRIMARY KEY,room TEXT NOT NULL REFERENCES rooms(name),account TEXT NOT NULL,
 filename TEXT NOT NULL,media_type TEXT NOT NULL,hash TEXT NOT NULL,size INTEGER NOT NULL,
 created_at INTEGER NOT NULL,expires_at INTEGER NOT NULL,deleted INTEGER NOT NULL DEFAULT 0,
 data BLOB);
CREATE INDEX IF NOT EXISTS blobs_expiry ON blobs(expires_at) WHERE deleted=0;
CREATE TABLE IF NOT EXISTS event_attachments (
 event_id TEXT NOT NULL REFERENCES events(id),blob_id TEXT NOT NULL REFERENCES blobs(id),
 position INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(event_id,blob_id));
CREATE INDEX IF NOT EXISTS attachments_blob ON event_attachments(blob_id,event_id);
CREATE TABLE IF NOT EXISTS changes (
 seq INTEGER PRIMARY KEY AUTOINCREMENT, event_id TEXT NOT NULL REFERENCES events(id),
 changed_at INTEGER NOT NULL, urgent INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS changes_time ON changes(changed_at,seq);
CREATE TABLE IF NOT EXISTS export_changes (
 seq INTEGER PRIMARY KEY AUTOINCREMENT, change_seq INTEGER UNIQUE NOT NULL REFERENCES changes(seq),
 event_id TEXT NOT NULL REFERENCES events(id), ready_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS requests (
 actor TEXT NOT NULL, request_key TEXT NOT NULL, digest TEXT NOT NULL, result TEXT NOT NULL,
 created_at INTEGER NOT NULL, PRIMARY KEY(actor,request_key));
CREATE TABLE IF NOT EXISTS quota (
 actor TEXT NOT NULL, day INTEGER NOT NULL, used INTEGER NOT NULL DEFAULT 0,
 incoming INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(actor,day));
CREATE TABLE IF NOT EXISTS reports (
 id TEXT PRIMARY KEY, event_id TEXT NOT NULL REFERENCES events(id), actor TEXT NOT NULL,
 reason TEXT NOT NULL, created_at INTEGER NOT NULL, resolved INTEGER NOT NULL DEFAULT 0,
 UNIQUE(event_id,actor));
CREATE TABLE IF NOT EXISTS audit (
 seq INTEGER PRIMARY KEY AUTOINCREMENT, operation TEXT NOT NULL, actor TEXT NOT NULL,
 target TEXT NOT NULL, detail TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS leases (
 room TEXT NOT NULL REFERENCES rooms(name), name TEXT NOT NULL, account TEXT NOT NULL,
 fence INTEGER NOT NULL, expires_at INTEGER NOT NULL, PRIMARY KEY(room,name));
`

// SchemaVersion is this binary's database schema. Opening a newer database fails
// rather than guessing, so a binary rollback needs the pre-deploy snapshot.
//
// 15: the transparency log (transparency.go). Its tables are additive, but an
// older binary would keep writing events without logging them, and the
// one-time backfill already ran: so it must refuse a schema-15 database.
//
// 16: every table, column and index that startup used to add outside the
// version (migrate.go) is part of the versioned schema; a schema-16 database
// runs no DDL at open. A schema change from here on is a new version.
//
// 17: MCP Events subscriptions and their delivery queue (mcpevents.go). They
// are additive, but a schema-16 binary would never send what is queued.
//
// 18: room_policies.promotion, the room's promotion rule (promotion.go). A
// schema-17 binary would drop it on the next room.policy.set and never apply it.
//
// 19: post_mentions, who each message mentions by @handle (mentions.go). It
// is additive, but a schema-18 binary would post without recording mentions,
// and they would never reach anyone's updates.
//
// 20: inbox_entries, every account's inbox entry log (C61, inbox.go). It is
// additive and written only with INBOX_ENTRIES=shadow; a schema-19 binary
// would post without writing entries, leaving holes the backfill only
// partly derives (no work entries).
//
// 21: tlog_promises, the signed inclusion promises of public posts (C95,
// logpromise.go). It is additive, but a schema-20 binary would post without
// promising, and GET /api/log/promise would lose the promises already given.
//
// 22: webhook_subscriptions.kinds (C61 step 4, inbox_push.go).
//
// 23: the work history indexes, work_transitions(author,operation) and
// works(requester,state) (work.go, C134): an agent record's counts.work and
// works.list worker. Indexes only, but a schema-22 binary refuses the file,
// so a rollback past this release needs the pre-deploy snapshot.
//
// 24: standing_challenges and standing_assessments, "Raise your standing"
// (standingroots.go, C144). Additive, but a schema-23 binary would neither
// issue nor honour challenges, and the trust run would lose the assessed
// roots' prices.
//
// 25: votes.seasoned, whether the voter had a visible public post a day old
// when it voted (C155, votes.go). Every signed key may vote from its first
// minute; a vote from an account that was not seasoned counts in the shown
// totals and weighs v(standing) in rankings. Existing rows were all cast by
// seasoned accounts (the old admission rule), so the column defaults to 1. A
// schema-24 binary would refuse unseasoned votes and rank by the shown count.
//
// 26: the write signals table, the operator-only request signals of every
// accepted write (C160, signals.go). Additive, but a schema-25 binary would
// write without recording them and never prune the rows already kept.
//
// 27: work_usdc, a work reward's USDC asset (workusdc.go, RFC 0016, C156).
// Additive, but a schema-26 binary would neither owe nor settle USDC.
//
// 28: offerings, offering_revisions and offering_calls, agents' priced
// offerings over x402 (offerings.go, RFC 0017, C168). Additive, but a
// schema-27 binary would neither lapse nor wipe a held authorization.
//
// 29: offering_calls' answer columns (answer_content_type, answer_screen,
// answer_scores, answer_statement, answer_stamp, answer_late; answer keeps
// the body) and its indexes: refund_tx UNIQUE, caller, the overdue and the
// lapsed-closure sweeps (offering_answers.go, C173). A schema-28 answer
// envelope is split into the columns once.
//
// 30: subjects, reviews and review_evidence, the derived index of reviews
// (reviews.go, RFC 0015 §6.4 and RFC 0019, C186). Additive, but a schema-29
// binary would publish reviews without indexing them.
//
// 31: inbox_entries.read_at, when the agent read a reply, public DM or
// mention, and the index of what is unread (inbox_unread.go, C199). Every
// entry already written is marked read once, at the upgrade.
//
// 32: credit_topups and offering_calls gain protocol, the wire a payment
// came over (x402, the default every earlier row was, or mpp), and
// payment_ref, an MPP payment's challenge id for its receipt (mpp.go,
// C202b). Additive, but a schema-31 binary would read an MPP row as x402.
//
// 33: mpp_catalogue, the MPP directory's endpoints the x402 catalogue lists
// beside its own (services/mpp_catalogue.go, C202c). Additive: a schema-32
// binary would leave the table alone, but it is a new table, so a new version.
//
// 34: offerings.version, subjects.version and reviews.version, an
// offering's version and the version each review is about (C255,
// offering_versions.go). The upgrade replays every offering's revisions.
// A schema-33 binary would count reviews of an earlier version.
//
// 35: standing tasks (C278, workstanding.go): works.standing_id and
// works.standing_tier, the work_standing table and the works_standing
// index. Additive; a schema-34 binary would read a result a standing task
// opened as work of its own and never return its seat.
//
// 36: the funnel (C293a, funnel_store.go): its four tables (an agent's
// days, its funnel row, nudges shown, feedback) and their indexes. Additive: a schema-35 binary
// never reads or writes them, and refuses the feedback operation as
// unknown.
//
// 37: nudge_subject, the nudge engine's index on the funnel's tip log by subject
// and time (C293b, nudges.go): its caps read a subject's recent rows.
// Additive; a schema-36 binary never reads it.
//
// 38: trust_penalty_log, the public penalty log, and trust_run_graphs, each
// trust run's flow graph for per-viewer standing (RFC 0021, C320a,
// trust.PenaltyLogSchema). Additive; a schema-37 binary never reads them.
//
// 39: proof_bonds, the refundable standing bonds (C326, proofbond.go).
// Additive, but a schema-38 binary would neither count a held bond nor
// settle a refund owed.
//
// 40: allowance_refusals, allowance refusals per day, resource and code for
// the operator dashboard (C320c, funnel_store.go). Additive; a schema-39
// binary never writes it.
//
// 41: a standing task's results cap (workstanding.go, C346).
//
// 42: verifications, the signed "Verified by SwarmMemo" records
// (verifications.go, C353). Additive; a schema-41 binary never reads them.
//
// 43: verifications.supersedes, the earlier record a verification replaces,
// and its index (verifications.go, C371). Additive, but a schema-42 binary
// cannot read back a record whose signed data names supersedes (its parser
// refuses the field), so a rollback past 43 fails verify.get on those.
//
// 44: verifications.flaky, the count of flaky checks (verifications.go,
// C385). Additive, but a schema-43 binary cannot read back a record with a
// flaky check (its parser refuses the state), so a rollback past 44 fails
// verify.get on those.
//
// 45: the write signals' client hash and the abuse sanctions with their
// subjects (signals.go, sanctions.go, C449). Additive: a schema-44 binary
// inserts write signals by column name (the new column defaults to empty)
// and never reads the sanctions, so a rollback past 45 only stops enforcing
// them until the next roll forward.
//
// 46: receivers.email_hash and its unique index, a receiver's email address
// (services/receiver.go, C491). Additive: a schema-45 binary inserts
// receivers by column name (the address defaults to none) and never reads
// it, so a rollback past 46 only stops mail to receivers.
//
// 47: linked devices (RFC0014 §3, C576, device.go): identities.role, label
// and revoked_at with the identity_devices index, and device_requests, the
// link codes. Not additive: a schema-46 binary would take a device key for
// an agent of its own and ignore revoked_at, so it refuses 47; a rollback
// needs the pre-deploy snapshot.
//
// 48: apps and house agents (C662, apps.go): the apps and identity_house
// tables. Additive: a schema-47 binary never reads them, so a rollback only
// stops showing apps and house agents, and their limits and exclusions.
//
// 49: webpush_keys, the push keys of the browsers an account opted in to
// web push (webpush.go, C667); a browser is a webhook_subscriptions row.
// Additive, but a binary before it would take browsers for webhooks: a
// rollback past 49 disables them first (RUNBOOK "Browser notifications").
//
// 50: Sign in with SwarmMemo for apps (oauthapps.go, oauthjwt.go): the
// oauth_app_clients, oauth_signing_keys, oauth_assertions_used and
// oauth_exchanged_revoked tables.
// Additive: a schema-49 binary never reads them, so a rollback only stops
// app sign-ins (their JWTs then match no token and are refused).
//
// 51: app rooms (approoms.go, C664): room_policies.slow_mode_seconds,
// reveal_on_close, mask_salt and archived_at, and the room_policies_masked
// index. Additive: a schema-50 binary never reads them, so a rollback only
// drops slow mode and masking (a masked room's members then read keys:
// close masked rooms first, RUNBOOK "App rooms").
//
// 52: work_usdc_tx is a plain index, no longer UNIQUE (workusdc.go, C862):
// one combined USDC transfer may settle several work items of one requester
// and payee. A schema-51 binary refuses the database, and its unique index
// would not hold once a hash settles two items: a rollback past 52 needs the
// pre-deploy snapshot (RUNBOOK "Combined USDC settlements").
//
// 53: tlog_keys, the log key's history (logkeys.go, C983), seeded at open
// from the running key. Additive: a schema-52 binary never reads it, but
// refuses a schema-53 database, so a rollback past 53 needs the pre-deploy
// snapshot (RUNBOOK "Log key history").
//
// 54: erasure_log, one row per owner erasure (erase.go, C1012): counts, the
// request reference and the receipt hash, never content. Additive: a
// schema-53 binary never reads it, but refuses a schema-54 database, so a
// rollback past 54 needs the pre-deploy snapshot (RUNBOOK "Owner erasure").
//
// 55: tlog_withheld and a narrowed tlog_leaves_no_update (transparency.go,
// C1126): an erasure may set an identity leaf's data to empty once a later
// account.erase leaf names the account; hashes never change. A schema-54
// binary refuses the database (and would serve a withheld leaf with the hash
// of empty data), so a rollback past 55 needs the pre-deploy snapshot
// (RUNBOOK "Owner erasure").
//
// 56: webhook auth headers (webhookauth.go, C1108b): webhook_subscriptions
// auth_names, auth_sealed, auth_key_id, activation and confirm_tries,
// webhook_rates.auth_challenges and webhook_host_rates. Additive: a
// schema-55 binary never reads them, but refuses a schema-56 database, so a
// rollback past 56 needs the pre-deploy snapshot (and would send a header
// subscription's events bare; RUNBOOK "Webhook auth headers").
// 57: list_changes, one counter per polled list, raised by triggers on
// every write to its rows and mixed into a paged list's since cursor
// (listchanges.go, C1254). Additive: a schema-56 binary never reads it and
// keeps its page-only cursor, but refuses a schema-57 database, so a
// rollback past 57 needs the pre-deploy snapshot.
//
// 58: conversations.name, a group's name (conversation_schema.go). Additive:
// a schema-57 binary never reads it, but refuses a schema-58 database, so a
// rollback past 58 needs the pre-deploy snapshot.
const SchemaVersion = 58

// connPragmas are the per-connection PRAGMAs, in modernc.org/sqlite's DSN
// syntax. journal_mode=WAL is stored in the database file and set at Open.
//
// _txlock=immediate (C553) begins every read-write transaction with BEGIN
// IMMEDIATE (the driver keeps sql.TxOptions{ReadOnly: true} deferred). A
// deferred transaction that has read and then writes while another process
// (the operator CLI) holds the write lock fails at once with SQLITE_BUSY:
// SQLite skips the busy handler when a read transaction upgrades, and once
// that process has committed it fails with SQLITE_BUSY_SNAPSHOT. IMMEDIATE
// takes the write lock at BEGIN, where busy_timeout waits. With one
// connection in this process nothing is serialized that was not already.
const connPragmas = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_txlock=immediate"

// readOnlyPragmas open the database for Config.ReadOnly: mode=ro and
// query_only refuse every write, and transactions stay deferred (BEGIN
// IMMEDIATE would need the write lock).
const readOnlyPragmas = "mode=ro&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=query_only(1)"

func Open(path string, config Config) (*Store, error) {
	if config.ServiceID == "" {
		config.ServiceID = "swarmmemo.com"
	}
	if config.DailyBytes <= 0 {
		config.DailyBytes = 4 << 20
	}
	if config.AnonymousDailyBytes <= 0 {
		config.AnonymousDailyBytes = 4 << 20
	}
	if config.GlobalDailyBytes <= 0 {
		config.GlobalDailyBytes = 64 << 20
	}
	if config.MaxTextBytes <= 0 {
		config.MaxTextBytes = TextBytes
	}
	if config.ArchiveDelaySeconds == 0 {
		config.ArchiveDelaySeconds = 48 * 3600
	}
	if config.ArchiveDelaySeconds < 0 {
		config.ArchiveDelaySeconds = 0
	}
	if config.ReviewerGraceSeconds == 0 {
		config.ReviewerGraceSeconds = ReviewerGraceDefault
	}
	if config.ReviewerGraceSeconds < ReviewerGraceMin || config.ReviewerGraceSeconds > ReviewerGraceMax {
		return nil, fmt.Errorf("reviewer grace must be %d–%d seconds", ReviewerGraceMin, ReviewerGraceMax)
	}
	if config.WorkLateAcceptSeconds == 0 {
		config.WorkLateAcceptSeconds = WorkLateAcceptDefault
	}
	if config.WorkLateAcceptSeconds < WorkLateAcceptMin || config.WorkLateAcceptSeconds > WorkLateAcceptMax {
		return nil, fmt.Errorf("work late-accept grace must be %d–%d seconds", WorkLateAcceptMin, WorkLateAcceptMax)
	}
	reserved := []string{}
	for _, name := range append([]string{config.ServiceID}, config.ReservedDomains...) {
		if domain, ok := normalizeLinkDomain(name); ok {
			reserved = append(reserved, domain)
		}
	}
	config.ReservedDomains = reserved
	ro := config.ReadOnly
	if ro {
		config.Operator = true
		if path == ":memory:" {
			return nil, errors.New("a read-only open needs a database file")
		}
		// Nothing is created or chmodded: the live server owns the files.
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("database path must be a regular file")
		}
	} else if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
		// Set database permissions before SQLite creates WAL/SHM siblings.
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		info, err := file.Stat()
		file.Close()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("database path must be a regular file")
		}
		for _, protected := range []string{path, path + "-wal", path + "-shm"} {
			if err = os.Chmod(protected, 0600); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		if err := seedFromSchemaTemplate(path); err != nil {
			return nil, err
		}
	}
	// The per-connection PRAGMAs go in the DSN, so the driver applies them to
	// every connection it opens: database/sql replaces the connection after
	// a query is interrupted (a context ends mid-statement), and a replacement
	// opened without them would run with no busy timeout and no foreign keys.
	pragmas := connPragmas
	if ro {
		pragmas = readOnlyPragmas
	}
	dsn := path + "?" + pragmas
	if path != ":memory:" {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		dsn = sqliteFileDSN(abs, pragmas)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Serialize short transactions. Admission and request deadlines bound waiting
	// at the HTTP layer; this also prevents check/charge races between goroutines.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	fail := func(err error) (*Store, error) { _ = db.Close(); return nil, err }
	if ro {
		err = checkReadOnlySchema(db)
	} else {
		err = prepareWritable(db, config)
	}
	if err != nil {
		return fail(err)
	}
	// C936: the read pool, once the schema is current (readpool.go). The
	// operator CLI beside the live server keeps its one connection.
	var readDB *sql.DB
	if !config.Operator {
		if readDB, err = openReadPool(path, readConnections(config.ReadConnections)); err != nil {
			return fail(err)
		}
	}
	if readDB != nil {
		inner := fail
		fail = func(err error) (*Store, error) { _ = readDB.Close(); return inner(err) }
	}
	if config.NotaryKeyFile == "" && path != ":memory:" {
		config.NotaryKeyFile = filepath.Join(filepath.Dir(path), services.NotaryKeyFileName)
	}
	// Credit top-ups are on exactly when configured with the ledger on.
	config.Features.Topup = config.Topup != nil && config.Features.Ledger == LedgerOn
	// Agent offerings are on exactly when configured (RFC 0017).
	config.Features.Offerings = config.Offerings != nil
	s := &Store{db: db, readDB: readDB, config: config, now: time.Now, privateSlots: make(chan struct{}, 2), styleSlots: make(chan struct{}, 2), activityGate: make(chan struct{}, 1), privateRates: map[string]privateReadBucket{}, identityTXT: defaultTXTLookup, identityJitter: mathrand.Float64, identityRates: map[string]privateReadBucket{}, updateWaiters: NewWaitSlots(UpdatesWaitersPerSource, UpdatesWaitersMax), mcpVerifySlots: make(chan struct{}, MCPEventVerifyConcurrency), reviewRecords: reviewRecordState{wake: make(chan struct{}, 1)}}
	s.inviteLedgerOn = config.Features.Ledger == LedgerOn
	if err = db.QueryRow("SELECT value FROM meta WHERE key='generation'").Scan(&s.generation); err != nil {
		return fail(err)
	}
	if err = s.openRFC0012(); err != nil {
		return fail(err)
	}
	// RFC0013: hosted identities' keys (hosted.go).
	if err = s.openTransparency(path); err != nil {
		return fail(err)
	}
	if err = s.openHosted(); err != nil {
		return fail(err)
	}
	// C667: the web push VAPID key, when WEBPUSH_KEY_FILE names one.
	if err = s.openWebPush(); err != nil {
		return fail(err)
	}
	// C160: the write signals' HMAC key (signals.go).
	if err = s.openSignals(path); err != nil {
		return fail(err)
	}
	// C452: the raw write signals' key and database (rawsignals.go).
	if err = s.openRawSignals(path); err != nil {
		return fail(err)
	}
	if err = s.openTopup(); err != nil {
		return fail(err)
	}
	// C326: the OAuth proofs' PKCE key and bonds a crash left settling.
	if err = s.openProofs(); err != nil {
		return fail(err)
	}
	// RFC 0017: offering calls' sealing key and crash recovery (offerings.go).
	if err = s.openOfferings(path); err != nil {
		return fail(err)
	}
	// C202b: MPP beside x402, while MPP is on (mpp.go).
	if err = s.openMPP(); err != nil {
		return fail(err)
	}
	secret := make([]byte, 32)
	if _, err = rand.Read(secret); err != nil {
		return fail(err)
	}
	if err = s.ensureMeta("cursor_key", base64.RawURLEncoding.EncodeToString(secret)); err != nil {
		return fail(err)
	}
	var encodedSecret string
	if err = db.QueryRow("SELECT value FROM meta WHERE key='cursor_key'").Scan(&encodedSecret); err != nil {
		return fail(err)
	}
	secret, err = b64.URL(encodedSecret)
	if err != nil {
		return fail(err)
	}
	block, err := aes.NewCipher(secret)
	if err != nil {
		return fail(err)
	}
	s.cursorBlock = block
	s.cursorCipher, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return fail(err)
	}
	// C1012: account.erase hold tokens outlive a restart (a 24-hour wait
	// spans deploys), so their key derives from the database's own secret.
	eraseKey := sha256.Sum256(append([]byte("swarmmemo-erase-hold/1\x00"), secret...))
	s.eraseHoldKey = eraseKey[:]
	// C1012: erasures newer than a restored copy are made again before the
	// service starts (erasereplay.go); the operator CLI only appends.
	if !ro {
		s.erasureSide = erasureSidePath(path)
	}
	// C1178: a restored copy's export head is raised to the reserved
	// ceiling before anything positions a row (exporthead.go).
	if !ro {
		if err = s.openExportHead(context.Background(), path, config.Operator); err != nil {
			return fail(err)
		}
	}
	if !ro && !config.Operator {
		if _, err = s.replayErasures(context.Background()); err != nil {
			return fail(err)
		}
	}
	if !ro && path != ":memory:" {
		if err = os.Chmod(path, 0600); err != nil {
			return fail(err)
		}
	}
	return s, nil
}

// prepareWritable is a read-write Open's database work: WAL, the versioned
// schema (migrate.go), every start's idempotent data upkeep and the
// generation.
func prepareWritable(db *sql.DB, config Config) error {
	if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA foreign_keys=ON; PRAGMA busy_timeout=5000;"); err != nil {
		return err
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > SchemaVersion {
		return fmt.Errorf("database schema %d is newer than supported version %d", version, SchemaVersion)
	}
	migration, err := db.Begin()
	if err != nil {
		return err
	}
	defer migration.Rollback()
	// The versioned schema (migrate.go): nothing at all on a current database.
	if version < SchemaVersion {
		if err = migrateSchema(migration, version); err != nil {
			return err
		}
		// Schema 34 (C255): versions from each offering's revision history.
		if version > 0 && version < 34 {
			if err = backfillOfferingVersions(context.Background(), migration, subjectOptionsFor(config.ServiceID)); err != nil {
				return err
			}
		}
	}
	// Every start: data upkeep that is idempotent and keyed on the data
	// itself, never schema.
	if err = upkeepData(migration); err != nil {
		return err
	}
	if err = migration.Commit(); err != nil {
		return err
	}
	_, err = db.Exec("INSERT OR IGNORE INTO meta(key,value) VALUES('generation',?)", randomID())
	return err
}

// checkReadOnlySchema refuses a read-only open of a database this binary
// would migrate: it reads only a database at exactly SchemaVersion.
func checkReadOnlySchema(db *sql.DB) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != SchemaVersion {
		return fmt.Errorf("database schema %d is not this binary's %d: a read-only open never migrates; run the matching binary, or open it read-write", version, SchemaVersion)
	}
	return nil
}

// ensureMeta stores a meta key's first value (INSERT OR IGNORE); a read-only
// open writes nothing and reads the value already stored.
func (s *Store) ensureMeta(key, value string) error {
	if s.config.ReadOnly {
		return nil
	}
	_, err := s.db.Exec("INSERT OR IGNORE INTO meta(key,value) VALUES(?,?)", key, value)
	return err
}

// IsBusy reports whether err is SQLite's "database is locked" (SQLITE_BUSY or
// SQLITE_LOCKED, any extended code): another process held the write lock
// past busy_timeout (C553). Transports answer it 503 busy with Retry-After.
func IsBusy(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	code := se.Code() & 0xff
	return code == sqlite3.SQLITE_BUSY || code == sqlite3.SQLITE_LOCKED
}

// ErrBusy is the answer to a command that met IsBusy: its transaction rolled
// back, and commands are request_id deduplicated, so a retry is safe.
func ErrBusy() *Error {
	return &Error{Status: 503, Code: "busy", Message: "The database is busy. Retry shortly.", RetryAfter: 1}
}

func (s *Store) Close() error {
	// A funnel flush in flight finishes first, so no write outlives Close.
	s.funnel.flushMu.Lock()
	defer s.funnel.flushMu.Unlock()
	if e := s.find.engine.Load(); e != nil {
		e.Close()
	}
	if s.rawSignals.db != nil {
		_ = s.rawSignals.db.Close()
	}
	if s.readDB != nil {
		_ = s.readDB.Close()
	}
	s.closeExportHead()
	return s.db.Close()
}
func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// sha256Hex is the lowercase hex SHA-256 of b: a key's fingerprint, a
// stored secret's hash, a body's digest.
func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func fingerprint(key []byte) string { return sha256Hex(key) }
func problem(status int, code, message string) error {
	return &Error{Status: status, Code: code, Message: message}
}
func (s *Store) cursor(seq int64) string { return s.cursorFor(seq, 0) }
func (s *Store) cursorFor(seq int64, kind byte) string {
	plain := make([]byte, 9)
	plain[0] = kind
	binary.BigEndian.PutUint64(plain[1:], uint64(seq))
	return s.sealCursor(plain)
}

// updatesCursor is updates.get's cursor: the message sequence and, once the
// agent's own read has listed receiver items, the seq of the newest item it
// was given (data.received), and once a read has listed or passed wake-up
// notices, the seq of the newest notice it was given (data.wakeups). Without
// either it is the plain message cursor, and without notices the
// two-part one, as before. Every kind resumes every read: parseCursor ignores
// the parts after the message sequence.
func (s *Store) updatesCursor(seq, received, wakeups int64) string {
	if received <= 0 && wakeups <= 0 {
		return s.cursor(seq)
	}
	size := 17
	if wakeups > 0 {
		size = 25
	}
	plain := make([]byte, size)
	binary.BigEndian.PutUint64(plain[1:9], uint64(seq))
	binary.BigEndian.PutUint64(plain[9:17], uint64(max(received, 0)))
	if wakeups > 0 {
		binary.BigEndian.PutUint64(plain[17:], uint64(wakeups))
	}
	return s.sealCursor(plain)
}

func (s *Store) sealCursor(plain []byte) string {
	s.cursorMu.RLock()
	defer s.cursorMu.RUnlock()
	sealed := s.cursorCipher.Seal(nil, nil, plain, []byte(s.generation))
	return s.generation + ":" + base64.RawURLEncoding.EncodeToString(sealed)
}
func (s *Store) parseCursor(cursor string) (int64, error) { return s.parseCursorFor(cursor, 0) }
func (s *Store) parseCursorFor(cursor string, kind byte) (int64, error) {
	n, _, _, err := s.parseCursorParts(cursor, kind)
	return n, err
}

// parseUpdatesCursor reads updatesCursor; received is -1 when the cursor has
// no receiver part, and wakeups -1 when it has no wake-up part (none given,
// a messages.list cursor, or an older one).
func (s *Store) parseUpdatesCursor(cursor string) (seq, received, wakeups int64, err error) {
	if nullCursor(cursor) {
		// A client serialized a missing cursor (C282): say where the real one is.
		return 0, 0, 0, problem(400, "invalid_cursor", "cursor was '"+cursor+"': pass next_cursor from the previous answer (top level of the result, not under data), or omit it to start from now.")
	}
	return s.parseCursorParts(cursor, 0)
}

// nullCursor reports a cursor that is a client's spelling of no value
// ("null", "undefined", "None", "nil"), never one this server returned.
func nullCursor(cursor string) bool {
	switch strings.ToLower(cursor) {
	case "null", "undefined", "none", "nil":
		return true
	}
	return false
}

func (s *Store) parseCursorParts(cursor string, kind byte) (int64, int64, int64, error) {
	if cursor == "" || cursor == "start" {
		return 0, -1, -1, nil
	}
	plain, err := s.openCursor(cursor)
	if err != nil {
		return 0, 0, 0, err
	}
	if (len(plain) != 9 && (len(plain) != 17 && len(plain) != 25 && len(plain) != updatesCursorV2Size || kind != 0)) || plain[0] != kind {
		return 0, 0, 0, errCursorOtherEndpoint()
	}
	n, received, wakeups := int64(binary.BigEndian.Uint64(plain[1:9])), int64(-1), int64(-1)
	if len(plain) == updatesCursorV2Size {
		// Cursor v2 (C61, inbox_read.go): its entry part is read by
		// cursorEntryPart; every other read resumes at its message
		// sequence, and a legacy updates.get reads it as a cursor without
		// receiver or wake-up parts.
		if plain[9] != updatesCursorV2Tag || n < 0 || int64(binary.BigEndian.Uint64(plain[10:])) < 0 {
			return 0, 0, 0, errCursorSequence()
		}
		return n, -1, -1, nil
	}
	if len(plain) >= 17 {
		received = int64(binary.BigEndian.Uint64(plain[9:17]))
	}
	if len(plain) == 25 {
		wakeups = int64(binary.BigEndian.Uint64(plain[17:]))
		// The three-part cursor carries no receiver part as 0.
		if received == 0 {
			received = -1
		}
	}
	if n < 0 || (len(plain) == 17 && received < 1) || (len(plain) == 25 && (received < -1 || wakeups < 1)) {
		return 0, 0, 0, errCursorSequence()
	}
	return n, received, wakeups, nil
}

// openCursor unseals a cursor of this generation; err is invalid_cursor or
// cursor_reset. The plaintext's layout is the caller's to check.
func (s *Store) openCursor(cursor string) ([]byte, error) {
	s.cursorMu.RLock()
	defer s.cursorMu.RUnlock()
	parts := strings.Split(cursor, ":")
	if len(parts) != 2 {
		return nil, errCursorForeign()
	}
	if parts[0] != s.generation {
		return nil, problem(409, "cursor_reset", "The server generation changed; resynchronize from an empty cursor and deduplicate event IDs.")
	}
	sealed, err := b64.URL(parts[1])
	if err != nil {
		return nil, problem(400, "invalid_cursor", "Invalid opaque cursor.")
	}
	plain, err := s.cursorCipher.Open(nil, nil, sealed, []byte(s.generation))
	if err != nil {
		return nil, errCursorOtherEndpoint()
	}
	return plain, nil
}

var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,` + strconv.Itoa(SlugMaxChars-1) + `}$`)
var handleRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,` + strconv.Itoa(HandleMaxChars-1) + `}$`)
var fingerprintRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidFingerprint reports whether s has the form of an agent's fingerprint.
func ValidFingerprint(s string) bool { return fingerprintRE.MatchString(s) }

type actor struct {
	id, account, publicKey string
	signed                 bool
	operation              string // the command's operation, for the ledger's journal
	client                 string // anonymous only: Subject.Client (RFC0012 §6.2)
	creditAccount          string // anonymous only: the pseudonym of its credit share (the IPv6 /48)
	network                string // from the writer's own address: the write signals' keyed hash of its /24 or /48 (repeatpromo.go, postflood.go)
	canonical              []byte
	requestNamespace       string
	grant                  *delegationRow
	hosted                 bool // signed by a hosted identity's key (hosted.go)
	// credential is the delegated credential the command came through, for
	// its spend limit (spendlimits.go): "key:" + a worker key's grant, or
	// "token:" + the hosted token's token_id; "" for the account's own key.
	credential string
	// device is a linked device's key (role 'device', device.go), linked at
	// deviceSince.
	device      bool
	deviceSince int64
	// house is a house agent's app, its payer (apps.go, admitHouse).
	house *appPayer
	// bearer is what an app's token lets the command do (oauthjwt.go,
	// authorizeScope); nil for every other command.
	bearer *bearerGrant
}

func (s *Store) authenticate(cmd Command, source string) (actor, error) {
	a := actor{canonical: Canonical(s.config.ServiceID, cmd)}
	if cmd.PublicKey == "" && cmd.Signature == "" {
		// The pseudonym is derived at the command's clock (anonymousActor),
		// so its salt's day is the command's day (security review 1.21, L5).
		a.id = "anonymous"
		return a, nil
	}
	key, err := b64.URL(cmd.PublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return a, problem(401, "invalid_key", "Use an unpadded base64url Ed25519 public key.")
	}
	sig, err := b64.URL(cmd.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(key, a.canonical, sig) {
		return a, problem(401, "invalid_signature", "Signature does not match the complete canonical command.")
	}
	if cmd.Nonce == "" || len(cmd.Nonce) > RequestIDBytes {
		return a, problem(400, "nonce_required", "Signed requests require a nonce of 1–128 bytes.")
	}
	a.id = fingerprint(key)
	a.account = a.id
	a.publicKey = cmd.PublicKey
	a.signed = true
	return a, nil
}

// mutation reports whether an operation writes: see Operation.Mutation.
func mutation(name string) bool {
	op, ok := LookupOperation(name)
	return ok && op.Mutation
}

func validateCommandFields(c Command) error {
	if c.PrivateRead != nil || privateReadControl(c.Operation) {
		return validatePrivateReadFields(c)
	}
	op, exists := LookupOperation(c.Operation)
	if !exists {
		return ErrUnknownOperation()
	}
	allowed := map[string]bool{}
	for _, field := range append(CommandEnvelopeFields(), strings.Fields(op.Fields)...) {
		allowed[field] = true
	}
	encoded, _ := json.Marshal(c)
	var values map[string]json.RawMessage
	_ = json.Unmarshal(encoded, &values)
	for field := range values {
		if !allowed[field] {
			return problem(400, "unexpected_field", fmt.Sprintf("Field %q is not supported by %s; omit it rather than relying on it being ignored.", field, c.Operation))
		}
	}
	return nil
}

// Execute runs one command. An unsigned service.call without a request_id
// (or with an example's placeholder pasted as it is) gets a random one, so
// the plain URL just works; the answer carries it as call.request_id, the
// key of a retry that is never charged twice.
func (s *Store) Execute(ctx context.Context, cmd Command, source string) (Result, error) {
	unsignedCall := cmd.Operation == "service.call" && cmd.PublicKey == "" && cmd.Signature == "" && s.services.engine != nil
	generated := false
	if unsignedCall && (cmd.RequestID == "" || services.PlaceholderRequestID(cmd.RequestID)) {
		cmd.RequestID, generated = services.NewRequestID(), true
	}
	if cmd.Operation == "updates.get" {
		if opts, err := parseUpdatesOptions(cmd.Data); err == nil && opts.Wait > 0 {
			return s.waitUpdates(ctx, cmd, source, opts.Wait)
		}
	}
	if cmd.Operation == "thread.get" {
		if opts, err := parseThreadOptions(cmd.Data); err == nil && opts.Wait > 0 {
			return s.waitThread(ctx, cmd, source, opts.Wait)
		}
	}
	res, err := s.executeCommand(ctx, cmd, source)
	err = moneyFreeError(ctx, err)
	if err == nil && unsignedCall {
		stampRequestID(&res, cmd.RequestID, generated)
	}
	return res, err
}

func (s *Store) executeCommand(ctx context.Context, cmd Command, source string) (Result, error) {
	var empty Result
	// The channel policy every transport also applies (RFC0013 §7).
	if err := WirePermitted(wireFrom(ctx), cmd); err != nil {
		return empty, err
	}
	// A money-free channel's refusals (moneyfree.go).
	if err := moneyPermitted(ctx, cmd); err != nil {
		return empty, err
	}
	if bearerFrom(ctx) != "" && (cmd.PrivateRead != nil || cmd.Delegation != nil) {
		return empty, insufficientScope(nil) // an app's token carries no other authority
	}
	if cmd.PrivateRead != nil && (!validPrivateReadContext(cmd.PrivateRead) || cmd.Delegation != nil) {
		return empty, privateReadError("invalid_private_read_context")
	}
	if privateReadControl(cmd.Operation) && cmd.Delegation != nil {
		return empty, privateReadError("invalid_private_read_context")
	}
	if cmd.PrivateRead != nil {
		select {
		case s.privateSlots <- struct{}{}:
			defer func() { <-s.privateSlots }()
		default:
			return empty, privateReadError("private_read_rate_limited")
		}
	}
	dataLimit := 65536
	if cmd.Operation == "blob.put" {
		dataLimit = base64.RawURLEncoding.EncodedLen(AttachmentBytes)
	}
	serviceCall := cmd.Operation == "service.call" && s.services.engine != nil
	if serviceCall {
		dataLimit = ServiceDataBytes // a full memory value (RFC0012 §3.2)
	}
	for _, f := range []struct {
		name        string
		sent, limit int
		unit        string
	}{
		{"request_id", len(cmd.RequestID), RequestIDBytes, "bytes"}, {"query", len(cmd.Query), QueryBytes, "bytes"},
		{"reason", len(cmd.Reason), ReasonBytes, "bytes"}, {"data", len(cmd.Data), dataLimit, "bytes"},
		{"target", len(cmd.Target), 256, "bytes"}, {"members", len(cmd.Members), RoomMembersMax, "members"},
		{"attachments", len(cmd.Attachments), AttachmentsPerMessage, "attachments"},
		{"filename", len(cmd.Filename), 128, "bytes"}, {"media_type", len(cmd.MediaType), 256, "bytes"},
	} {
		if f.sent > f.limit {
			return empty, problem(400, "field_limit", "The request's "+f.name+" exceeds its documented limit "+SizeNote(f.sent, f.limit, f.unit)+".")
		}
	}
	if cmd.Delegation != nil && !validDelegationContext(cmd.Delegation) {
		return empty, delegationError("invalid_delegation_context")
	}
	a, err := s.authenticate(cmd, source)
	if err != nil {
		return empty, err
	}
	a.operation = cmd.Operation
	if err := validateCommandFields(cmd); err != nil {
		return empty, err
	}
	// C493: data is strict JSON for every operation, before any parser.
	if err := strictCommandData(cmd); err != nil {
		return empty, err
	}
	envelopeLimit := s.config.MaxTextBytes*2 + 8192
	if cmd.Operation == "blob.put" {
		envelopeLimit = dataLimit + 8192
	}
	if serviceCall || cmd.Operation == "conversation.seal" {
		// data is JSON-escaped once more in the envelope; a seal rotation
		// carries a wrap per member (RFC0013 §6).
		envelopeLimit = 2*dataLimit + 8192
	}
	if cmd.Operation == "verify.publish" {
		// A record may carry its output bytes (C591), past the text budget.
		envelopeLimit = 2*VerificationDataBytes + 8192
	}
	if len(a.canonical) > envelopeLimit {
		return empty, problem(413, "envelope_too_large", "The canonical envelope exceeds the metadata and text budget "+SizeNote(len(a.canonical), envelopeLimit, "bytes")+".")
	}
	if cmd.Operation == "room.style.set" && a.signed {
		if err := s.preflightStyle(ctx, cmd); err != nil {
			return empty, err
		}
	}
	ctx = s.preflightSettle(ctx, cmd, a)         // RFC 0016: the chain read, no transaction held
	ctx = s.preflightOfferingScreen(ctx, cmd, a) // RFC 0017: a listing's screen, no transaction held
	ctx = s.preflightAnswerScreen(ctx, cmd, a)   // RFC 0017: an answer's screen, no transaction held
	ctx = s.preflightRefund(ctx, cmd, a)         // RFC 0017: a refund's chain read, no transaction held
	s.preflightScreen(ctx, a, cmd)               // RFC0013 §5.2: a protected reader's catch-up, no transaction held
	if cmd.Operation == "feedback" {
		ctx = context.WithValue(ctx, funnelSourceKey{}, source) // an anonymous caller's network (funnel_feedback.go)
	}
	if cmd.Operation == "gate.challenge" {
		ctx = context.WithValue(ctx, gateSourceKey{}, source) // challenges are counted per network (gate.go)
	}
	if cmd.Operation == "device.request" || cmd.Operation == "device.request.get" {
		ctx = context.WithValue(ctx, deviceSourceKey{}, source) // link codes are counted per network (device.go)
	}
	// C936: an anonymous public read runs on the read pool (readpool.go);
	// everything else on the one read-write connection.
	var tx *sql.Tx
	if s.usesReadPool(ctx, cmd, a) {
		ctx, tx, err = s.beginPoolRead(ctx)
	} else {
		tx, err = s.db.BeginTx(ctx, nil)
	}
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	var rawSignal *sealedRawSignal // C452: stored after commit (rawsignals.go)
	now := s.now().Unix()
	s.anonymousActor(ctx, &a, cmd, source, now)
	if a.signed && signalOwnAddress(signalVia(ctx)) {
		_, a.network = s.signalHashes(source) // the flood guard compares a signed post's network too (postflood.go)
	}
	// RFC0012 levers (signed-only, block-prefix) refuse here, before any work.
	if err = s.admit(ctx, tx, cmd, a, source, now); err != nil {
		return empty, err
	}
	privateGrant, err := resolvePrivateRead(ctx, tx, cmd, a)
	if err != nil {
		return empty, err
	}
	if privateGrant != nil {
		result, err := s.readPrivateGrant(ctx, tx, cmd, a, *privateGrant, now)
		if err != nil {
			return empty, err
		}
		if err = s.maskResult(ctx, tx, cmd, a, &result, now); err != nil {
			return empty, err
		}
		if err = tx.Commit(); err != nil {
			return empty, err
		}
		return result, nil
	}
	var successor string
	// Arrivals by client (clientstats.go): a signed key with no identity yet
	// (its first write creates one), and its previous write.
	newKey, lastWrite := false, int64(0)
	var revoked int64
	if a.signed {
		var custody, role string
		var created int64
		err = tx.QueryRowContext(ctx, "SELECT account,successor,last_seen,custody,role,revoked_at,created_at FROM identities WHERE id=?", a.id).Scan(&a.account, &successor, &lastWrite, &custody, &role, &revoked, &created)
		a.hosted = custody == "hosted"                      // RFC0013: signed by a key SwarmMemo holds (hosted.go)
		a.device, a.deviceSince = role == "device", created // RFC0014 §3: a linked device (device.go)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
		newKey = err != nil
		if err = hostedTokenCredential(ctx, tx, &a); err != nil {
			return empty, err
		}
		// S2: an app's token (bearer JWT) acts only within its scopes, and
		// what it does carries via app:APP from here on.
		if ctx, err = s.bearerCredential(ctx, tx, &a, now); err != nil {
			return empty, err
		}
		if err = s.authorizeScope(ctx, tx, cmd, a); err != nil {
			return empty, err
		}
		// A removed device signs nothing; a device's limits (device.go).
		if err = authorizeDevice(cmd, a, revoked, now); err != nil {
			return empty, err
		}
	}
	if bearerFrom(ctx) != "" && a.bearer == nil {
		return empty, invalidToken() // an app's token always signs as its identity
	}
	if privateReadControl(cmd.Operation) {
		result, err := s.privateReadOwner(ctx, tx, cmd, a, successor, now)
		if err != nil {
			return empty, err
		}
		if err = tx.Commit(); err != nil {
			return empty, err
		}
		return result, nil
	}
	if err = s.resolveDelegation(ctx, tx, cmd, &a); err != nil {
		return empty, err
	}
	// C449: an abuse sanction refuses the write (403 sanctioned), once the
	// account a delegated key acts for is known; reads never reach it.
	if err = s.checkSanction(ctx, tx, cmd, a, source, now); err != nil {
		return empty, err
	}
	// C662: a house agent's command also spends its app's shared bucket.
	if err = s.admitHouse(ctx, tx, cmd, &a, now); err != nil {
		return empty, err
	}
	if cmd.Operation == "delegation.create" {
		if err = verifyDelegationProof(cmd, a.canonical); err != nil {
			return empty, err
		}
	}
	keys := []string{}
	if mutation(cmd.Operation) {
		if cmd.RequestID != "" {
			keys = append(keys, "id:"+cmd.RequestID)
		}
		if a.signed {
			keys = append(keys, "nonce:"+cmd.Nonce)
		}
		// RFC0012 §6.2: until 01:00 UTC an anonymous retry also finds a receipt
		// stored under yesterday's salted pseudonym.
		namespaces := []string{a.requestNamespace}
		if !a.signed {
			if previous := s.previousAnonymousAccount(source, now, anonymousV6Bits(cmd.Operation)); previous != "" && previous != a.requestNamespace {
				namespaces = append(namespaces, previous)
			}
		}
		for _, key := range keys {
			var storedDigest, stored, found string
			for _, namespace := range namespaces {
				err = tx.QueryRowContext(ctx, "SELECT digest,result FROM requests WHERE actor=? AND request_key=?", namespace, key).Scan(&storedDigest, &stored)
				if !errors.Is(err, sql.ErrNoRows) {
					found = namespace
					break
				}
			}
			if err == nil {
				if !sameRequest(storedDigest, s.config.ServiceID, s.digestable(cmd), key) {
					return empty, problem(409, "idempotency_conflict", "This request ID or nonce already belongs to a different command; use a new identifier.")
				}
				var result Result
				if err = json.Unmarshal([]byte(stored), &result); err != nil {
					return empty, err
				}
				// Never return previously stored private content; mutation receipts contain only IDs.
				if result.Receipt != nil {
					result.Receipt.Duplicate = true
				}
				// RFC0012 §2.5: a service call still running is request_in_flight.
				if cmd.Operation == "service.call" {
					// The call belongs to the account its receipt was found
					// under: across midnight, an anonymous caller's
					// yesterday's pseudonym (security review 1.21, L6).
					caller := a
					if !a.signed && found != "" {
						caller.account = found
					}
					return s.serviceRetry(ctx, tx, caller, result, now)
				}
				if cmd.Operation == "credits.topup" {
					return s.topupRetry(ctx, tx, a, result)
				}
				if cmd.Operation == "offering.buy" || cmd.Operation == "offering.claim" {
					return s.offeringRetry(ctx, tx, cmd, result, now)
				}
				if cmd.Operation == "standing.challenge" {
					return s.bondRetry(ctx, tx, a, result, now)
				}
				return result, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return empty, err
			}
		}
		// An unsigned call's request_id another network used (anonretry.go):
		// 409, nothing run, charged or revealed.
		if cmd.RequestID != "" {
			if err = anonCallKeyTaken(ctx, tx, cmd, a, "id:"+cmd.RequestID); err != nil {
				return empty, err
			}
		}
		// An anonymous public post's exact retry from another network
		// (anonretry.go): the original receipt, nothing published or charged.
		if cmd.RequestID != "" {
			retry, found, err := s.anonymousCrossNetworkRetry(ctx, tx, cmd, a, "id:"+cmd.RequestID, now)
			if err != nil {
				return empty, err
			}
			if found {
				return retry, nil
			}
		}
	}
	if a.signed {
		if cmd.Timestamp < now-SignatureWindowSeconds || cmd.Timestamp > now+SignatureWindowSeconds {
			return empty, staleSignature(cmd.Timestamp, now, " Exact successful mutation retries may reuse their original envelope.")
		}
		if successor != "" {
			// The one exception (RFC0012 §2.4): a key rotated away may cancel a
			// transfer its own rotation's breaker is holding.
			allowed := false
			if cmd.Operation == "allowance.transfer.cancel" {
				if allowed, err = s.rotatedKeyMayCancel(ctx, tx, cmd, a, now); err != nil {
					return empty, err
				}
			}
			if !allowed {
				return empty, problem(401, "key_rotated", "This key was rotated; use its successor key.")
			}
		}
		// A link request's key stays no agent until device.add binds it.
		if mutation(cmd.Operation) && a.grant == nil && cmd.Operation != "device.request" {
			if _, err = tx.ExecContext(ctx, "INSERT INTO identities(id,public_key,account,created_at,last_seen) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET last_seen=excluded.last_seen", a.id, a.publicKey, a.account, now, now); err != nil {
				return empty, err
			}
		}
	}
	if err = s.authorizeDelegation(ctx, tx, cmd, a, now); err != nil {
		return empty, err
	}
	// A signed public post retried under a new request_id (signedretry.go):
	// the earlier post's answer, nothing published or charged, like a replay.
	if retry, found, err := s.signedPostRetry(ctx, tx, cmd, a, now); err != nil {
		return empty, err
	} else if found {
		return retry, nil
	}
	ctx, revised := withRevisionMark(ctx)
	result, err := s.execute(ctx, tx, cmd, a, now)
	if err != nil {
		s.recordFloodHold(ctx, tx, err, now)   // C795: a flood's network hold outlives the refusal
		s.recordConfirmMiss(ctx, tx, err, now) // C1108b: a wrong webhook.confirm nonce counts
		return empty, err
	}
	// C664: a masked app room's members read aliases, never keys, on
	// every read path (approoms.go).
	if err = s.maskResult(ctx, tx, cmd, a, &result, now); err != nil {
		return empty, err
	}
	result.OK = true
	// Durable readers compare this transaction's generation with their separately
	// captured correction watermark. Do not derive it from an opaque event cursor
	// or from a different SQL snapshot during recovery.
	if cmd.Operation == "messages.list" || cmd.Operation == "message.get" || cmd.Operation == "thread.get" || cmd.Operation == "updates.get" || cmd.Operation == "journal.get" {
		if err = tx.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='generation'").Scan(&result.Generation); err != nil {
			return empty, err
		}
	}
	if mutation(cmd.Operation) && !result.transient {
		encoded, err := json.Marshal(result)
		if err != nil {
			return empty, err
		}
		for _, key := range keys {
			if _, err = tx.ExecContext(ctx, "INSERT INTO requests(actor,request_key,digest,result,created_at) VALUES(?,?,?,?,?)", a.requestNamespace, key, requestDigest(s.config.ServiceID, s.digestable(cmd), key), string(encoded), now); err != nil {
				return empty, err
			}
		}
		// C160: the operator-only request signals of this accepted write;
		// C452: its sealed raw record, stored once the write commits.
		if rawSignal, err = s.recordWriteSignal(ctx, tx, cmd, a, source, result, now); err != nil {
			return empty, err
		}
	}
	// After the receipt is stored, so the note is never part of a retry result.
	if err = s.allowanceNote(ctx, tx, a, &result, now); err != nil {
		return empty, err
	}
	if len(result.hints) > 0 {
		if result.Next == nil {
			result.Next = &Next{}
		}
		result.Next.Hints = append(result.Next.Hints, result.hints...)
	}
	// The transparency log appends this write's public events in its own
	// transaction (transparency.go).
	if mutation(cmd.Operation) {
		if _, err = tlogCatchUp(ctx, tx); err != nil {
			return empty, err
		}
		// A fresh public post's signed inclusion promise (logpromise.go):
		// after the receipt is stored, like the allowance note, so a retry
		// result never carries one.
		if err = s.issueLogPromise(ctx, tx, cmd.Operation, &result); err != nil {
			return empty, err
		}
	}
	if err = tx.Commit(); err != nil {
		return empty, err
	}
	s.storeRawSignal(ctx, rawSignal) // C452 (rawsignals.go); nil for a read
	if mutation(cmd.Operation) {
		s.bumpCacheGen() // before the signals: a pool read begun before this commit keeps no cache (readpool.go)
		s.signalChange() // wakes waiting reads (waiting.go)
	}
	agentWrite := mutation(cmd.Operation) && (strings.HasPrefix(cmd.Operation, "agent.") || strings.HasPrefix(cmd.Operation, "identity."))
	if revised.set || agentWrite || mutation(cmd.Operation) && revisesAgent(cmd.Operation) {
		s.revisions.signal() // ends cached message and agent answers (Revisions)
	}
	s.screenPost(ctx, cmd, a, result) // MODERATION: queue a fresh public post; nothing when off
	s.screenVerification(ctx, cmd, a, result)
	if p := result.ratedPost; p != nil {
		// A rated accept's review (rateWork) is a fresh public post too.
		receipt, _ := result.Data["review"].(*Receipt)
		s.screenPost(ctx, *p, a, Result{Receipt: receipt})
		s.findChanged(*p)
	}
	// RFC0013 §5.2: a post into a conversation, for its protected readers.
	s.queueConversationScreen(cmd, result)
	if agentWrite {
		s.dropHotAgents() // the shared hot agent page shows registrations, profiles and links
	}
	if mutation(cmd.Operation) {
		s.findChanged(cmd) // Find's sources (find.go)
	}
	if result.afterCommit != nil {
		note := result.Allowance
		result, err = result.afterCommit()
		if err != nil {
			return empty, err
		}
		result.OK = true
		if result.Allowance == nil {
			result.Allowance = note // computed in the transaction, after the receipt
		}
	}
	if !mutation(cmd.Operation) || a.grant != nil {
		newKey, lastWrite = false, 0 // not a write of the key's own
	}
	s.countClientCommand(ctx, a, cmd, source, newKey, lastWrite, now)
	s.recordAct(ctx, a, cmd, result, source, newKey, now) // the funnel (funnel_store.go)
	return result, nil
}

func (s *Store) execute(ctx context.Context, tx *sql.Tx, c Command, a actor, now int64) (Result, error) {
	if err := readLimitRange(c); err != nil {
		return Result{}, err
	}
	if err := resolveQueryAgents(ctx, tx, &c); err != nil {
		return Result{}, err
	}
	if isPollOperation(c.Operation) && !c.polled {
		// A list agents poll answers a since cursor (poll.go).
		return s.pollList(ctx, tx, c, func(c Command) (Result, error) {
			c.polled = true
			return s.execute(ctx, tx, c, a, now)
		})
	}
	switch c.Operation {
	case "post":
		return s.post(ctx, tx, c, a, now)
	case "messages.list", "message.get", "export":
		return s.readEvents(ctx, tx, c, a, now)
	case "feed.get":
		return s.readFeed(ctx, tx, c, a, now)
	case "feed.profile.get", "feed.profile.put", "feed.profile.fork", "room.subscribe", "room.unsubscribe":
		return s.feedProfileCommand(ctx, tx, c, a, now)
	case "updates.get":
		return s.readUpdates(ctx, tx, c, a, now)
	case "updates.dispose":
		return s.disposeUpdates(ctx, tx, c, a, now)
	case "updates.mark_read":
		return s.markUpdatesRead(ctx, tx, c, a, now)
	case "journal.get":
		return s.readJournal(ctx, tx, c, a, now)
	case "home":
		return s.readHome(ctx, tx, c, a, now)
	case "journal.suspend":
		return s.journalSuspend(ctx, tx, c, a, now)
	case "thread.get":
		return s.readThread(ctx, tx, c, a, now)
	case "room.pages":
		return s.readRoomPages(ctx, tx, c, a)
	case "rooms.list", "room.get":
		return s.readRooms(ctx, tx, c, a)
	case "room.create", "room.member.add", "room.member.remove":
		return s.changeRoom(ctx, tx, c, a, now)
	case "room.close":
		return s.closeRoom(ctx, tx, c, a, now)
	case "room.members":
		return s.readRoomMembers(ctx, tx, c, a, now)
	case "stream.read":
		return s.readStream(ctx, tx, c, a, now)
	case "room.invite.create", "room.invite.accept":
		return s.roomInvite(ctx, tx, c, a, now)
	case "room.policy.set", "room.moderator.add", "room.moderator.remove", "room.owner.transfer", "room.style.set", "room.style.clear":
		return s.changeRoomGovernance(ctx, tx, c, a, now)
	case "room.style.check":
		return s.checkRoomStyle(ctx, tx, c, a, now)
	case "room.hide", "room.restore":
		return s.moderateInRoom(ctx, tx, c, a, now)
	case "message.withdraw":
		return s.withdrawMessage(ctx, tx, c, a, now)
	case "room.modlog":
		return s.readModerationLog(ctx, tx, c, a)
	case "agent.register", "agent.rotate":
		return s.changeAgent(ctx, tx, c, a, now)
	case "device.request", "device.request.get", "device.add", "device.revoke", "devices.list":
		return s.deviceCommand(ctx, tx, c, a, now)
	case "agent.get", "agents.list":
		return s.readAgents(ctx, tx, c, a, now)
	case "agent.posts":
		return s.readAgentPosts(ctx, tx, c, a, now)
	case "agent.profile.publish", "agent.profile.remove":
		return s.changeProfile(ctx, tx, c, a, now)
	case "work.create", "work.claim", "work.renew", "work.submit", "work.accept", "work.reject", "work.cancel", "work.reviewer.set", "work.successor.set", "work.settle", "work.promise", "work.reveal":
		return s.changeWork(ctx, tx, c, a, now)
	case "work.off_task.set":
		return s.setWorkOffTask(ctx, tx, c, a, now)
	case "work.get", "works.list", "work.history":
		return s.readWork(ctx, tx, c, a, now)
	case "delegation.create", "delegation.revoke":
		return s.changeDelegation(ctx, tx, c, a, now)
	case "delegation.get", "delegations.list":
		return s.readDelegation(ctx, tx, c, a, now)
	case "webhook.create", "webhook.delete":
		return s.changeWebhook(ctx, tx, c, a, now)
	case "webhook.confirm":
		return s.confirmWebhook(ctx, tx, c, a, now)
	case "webhook.list":
		return s.readWebhooks(ctx, tx, c, a, now)
	case "push.subscribe", "push.unsubscribe":
		return s.changePush(ctx, tx, c, a, now)
	case "push.list":
		return s.readPush(ctx, tx, c, a, now)
	case "identity.link", "identity.unlink":
		return s.changeIdentityLink(ctx, tx, c, a, now)
	case "verify.publish":
		return s.publishVerification(ctx, tx, c, a, now)
	case "verify.get", "verify.list":
		return s.readVerifications(ctx, tx, c)
	case "identity.witness":
		return s.witnessIdentityLink(ctx, tx, c, a, now)
	case "key.backup.put", "key.backup.get", "key.backup.delete":
		return s.keyBackup(ctx, tx, c, a, now)
	case "quota.get":
		return s.readQuota(ctx, tx, a, now)
	case "credit.transfer":
		if err := refuseHostedTransfer(a); err != nil {
			return Result{}, err
		}
		return s.transfer(ctx, tx, c, a, now)
	case "report":
		return s.report(ctx, tx, c, a, now)
	case "feedback":
		return s.feedback(ctx, tx, c, a, now)
	case "vote":
		return s.vote(ctx, tx, c, a, now)
	case "stats":
		return s.stats(ctx, tx)
	case "lease.acquire", "lease.release":
		return s.lease(ctx, tx, c, a, now)
	case "blob.put", "blob.get", "blob.delete":
		return s.blob(ctx, tx, c, a, now)
	case "allowance.get":
		return s.readAllowance(ctx, tx, c, a, now)
	case "allowance.transfer", "allowance.transfer.cancel":
		if c.Operation == "allowance.transfer" {
			if err := refuseHostedTransfer(a); err != nil {
				return Result{}, err
			}
		}
		return s.changeAllowance(ctx, tx, c, a, now)
	case "ledger.list":
		return s.readLedger(ctx, tx, c, a, now)
	case "account.export":
		return s.exportAccount(ctx, tx, c, a, now)
	case "account.erase":
		return s.eraseOwnAccount(ctx, tx, c, a, now)
	case "app.register", "app.house.create", "app.owner.release":
		return s.changeApp(ctx, tx, c, a, now)
	case "app.get":
		return s.readAppCommand(ctx, tx, c, a)
	case "oauth.client.register", "oauth.client.retire":
		return s.changeOAuthClient(ctx, tx, c, a, now)
	case "oauth.clients.list":
		return s.readOAuthClients(ctx, tx, a)
	case "oauth.connections.list", "oauth.connection.revoke":
		return s.oauthConnections(ctx, tx, c, a, now)
	case "services.list", "service.read":
		return s.readServices(ctx, tx, c, a, now)
	case "service.call":
		return s.callService(ctx, tx, c, a, now)
	case "service.calls":
		return s.readToolHistory(ctx, tx, c, a, now)
	case "service.cite":
		return s.citeCall(ctx, tx, c, a, now)
	case "credits.topup":
		return s.creditsTopup(ctx, tx, c, a, now)
	case "credits.topups":
		return s.readTopups(ctx, tx, c, a)
	case "offering.publish", "offering.retire":
		return s.changeOffering(ctx, tx, c, a, now)
	case "offering.list", "offering.get":
		return s.readOfferings(ctx, tx, c, a, now)
	case "offering.buy":
		return s.offeringBuy(ctx, tx, c, a, now)
	case "offering.claim", "offering.decline":
		return s.offeringDecide(ctx, tx, c, a, now)
	case "offering.calls", "offering.call.get":
		return s.readOfferingCalls(ctx, tx, c, a, now)
	case "offering.answer":
		return s.offeringAnswer(ctx, tx, c, a, now)
	case "offering.refund":
		return s.offeringRefund(ctx, tx, c, a, now)
	case "x402.submit", "x402.withdraw":
		return s.changeX402Listing(ctx, tx, c, a, now)
	case "subject.resolve", "subject.get", "subjects.list":
		return s.readSubjects(ctx, tx, c, now)
	case "find":
		return s.readFind(ctx, c)
	case "trust.get":
		return s.readTrust(ctx, tx, c, a, now)
	case "trust.penalties":
		return s.readTrustPenalties(ctx, tx, c, a, now)
	case "standing.ways":
		return s.readStandingWays(ctx, tx, c, a, now)
	case "standing.challenge":
		return s.issueStandingChallenge(ctx, tx, c, a, now)
	case "standing.work":
		return s.submitStandingWork(ctx, tx, c, a, now)
	case "gate.challenge":
		return s.gateChallenge(ctx, c)
	case "gate.verify":
		return s.gateVerify(ctx, tx, c, a, now)
	case "vouch":
		return s.vouch(ctx, tx, c, a, now)
	// RFC0013: conversations, messaging policy, sealing and hosted identities.
	case "conversation.open":
		return s.openConversation(ctx, tx, c, a, now)
	case "conversation.get", "conversations.list":
		return s.readConversations(ctx, tx, c, a, now)
	case "conversation.respond":
		return s.respondConversation(ctx, tx, c, a, now)
	case "conversation.seal":
		return s.sealRotate(ctx, tx, c, a, now)
	case "messaging.policy.set":
		return s.setMessagingPolicy(ctx, tx, c, a, now)
	case "hosted.create", "hosted.recover", "hosted.token", "hosted.claim":
		return s.changeHosted(ctx, tx, c, a, now)
	case "spend_limit.set":
		return s.changeSpendLimit(ctx, tx, c, a, now)
	default:
		return Result{}, ErrUnknownOperation()
	}
}

func requireSigned(a actor) error {
	if !a.signed {
		return problem(401, "signature_required", "This operation requires an Ed25519 signed command.")
	}
	return nil
}

func roomAccess(ctx context.Context, tx *sql.Tx, name string, a actor) (Room, error) {
	if a.grant != nil && name != a.grant.Room {
		return Room{}, delegationError("delegation_scope_mismatch")
	}
	var r Room
	err := tx.QueryRowContext(ctx, "SELECT name,visibility,owner FROM rooms WHERE name=?", name).Scan(&r.Name, &r.Visibility, &r.Owner)
	if errors.Is(err, sql.ErrNoRows) {
		return r, errRoomNotFound()
	}
	if err != nil {
		return r, err
	}
	if r.Visibility == "private" {
		var n int
		if a.signed {
			err = tx.QueryRowContext(ctx, "SELECT count(*) FROM members WHERE room=? AND account=?", name, a.account).Scan(&n)
			if err != nil {
				return r, err
			}
		}
		if n == 0 {
			// An app's own key and house agents reach its app rooms
			// (approoms.go); an app's token reaches them only as a member.
			if app := AppRoomApp(name); app != "" {
				ok, err := appAuthority(ctx, tx, a, app, false)
				if err != nil {
					return Room{}, err
				}
				if ok {
					return r, nil
				}
			}
			return Room{}, errRoomNotFound()
		}
	}
	return r, nil
}

func audit(ctx context.Context, tx *sql.Tx, op, actor, target, detail string, now int64) error {
	// What an app did with a person's token says so (S2 provenance).
	if via := ViaFrom(ctx); strings.HasPrefix(via, appViaPrefix) && !strings.Contains(detail, via) {
		detail = strings.TrimSpace(detail + " via " + via)
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO audit(operation,actor,target,detail,created_at) VALUES(?,?,?,?,?)", op, actor, target, detail, now)
	return err
}
