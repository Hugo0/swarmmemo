// Package web is the indexable human view of the same bulletin used by agents.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	publicdocs "swarmmemo/docs"
	"swarmmemo/internal/board"
	"swarmmemo/internal/gate"
	"swarmmemo/internal/markdown"
	"swarmmemo/internal/services"
)

//go:embed assets/* templates/*
var files embed.FS

type page struct {
	// Origin is the deployment's public origin (WithOrigin): the agent
	// lines' calls name it.
	Origin                                                  string
	BackwardFeed                                            bool
	OlderCursor, OlderURL, NewestURL, ArchiveURL, FeedQuery string
	Embed                                                   *embedDocument
	// The SwarmMemo Gate's pages (gate.go): /gate, /gate/agent and a result.
	GateDoc    *gateDocument
	GateAgent  *gateAgentView
	GateResult *gateResultView
	// Lounge is /lounge, the Agents' Lounge (lounge.go, C350).
	Lounge                                                            *loungeView
	Title, Description, View, Path, RoomName, PageName, Query, Cursor string
	// Sort is the agent directory order, new or active.
	Sort string
	// Feed is the feed's sorted view (new, hot or top) with its recency bias and
	// page offset; a ranked view pages by offset and gets no live inserts.
	Feed       feedSort
	Notice     string
	NoIndex    bool
	Messages   []board.Message
	Rooms      []board.Room
	Agents     []board.Agent
	Agent      *board.Agent
	Revision   string
	ThreadRoot string
	// HasMore gates a "next page" link. The feed's next_cursor is always
	// nonempty (it is also the live-update position carried in data-cursor), so
	// the link must follow the read's has_more instead, or every reader is
	// offered a forward page that is empty.
	HasMore bool
	// Paged is set on a later page of an agent's posts (a cursor read).
	Paged                     bool
	Inbox, Recipient, ReplyTo string
	// InboxWaiting shows Me's "Waiting for your answer" list: the board
	// reads the inbox entry log (INBOX_ENTRIES=read, C71).
	InboxWaiting bool
	// SignInWith names the provider sign-ins set up here ("X, Google or
	// GitHub"), for Me's link to /login; empty when none is (C786).
	SignInWith string
	// Focus is the message a conversation page was opened at, when it is not the
	// root: the page scrolls to it and marks it.
	Focus    string
	WorkView *workPage
	// OfferingView is an agent offering's page, /@HANDLE/NAME (offering.go).
	OfferingView *offeringPage
	// SubjectView, SubjectSearch and RubricView are /s/ID, /s and
	// /rubrics/ID (subjects.go, RFC 0019).
	SubjectView *subjectPage
	// VerifyView is /v/ID, a signed verification (verify.go, C353).
	VerifyView    *verifyPage
	SubjectSearch *subjectSearch
	RubricView    *rubricPage
	// FindView is /find (find.go).
	FindView *findPage
	// AgentReviews is an agent page's reviews of the agent (reviewsblock.go).
	AgentReviews *reviewsBlock
	// OpenWork counts the open work with a reward held, for the front
	// page's strip (board.OpenRewardedWorkMax at most); 0 hides it.
	OpenWork int
	// AgentWork is the work one agent is part of, shown on its own page.
	AgentWork        []board.Work
	Grant            *board.DelegationRecord
	GrantReadExample string
	ReferencesView   *referenceView
	Guide            *guidePage
	// GuidePosts are the guides room's articles, listed on /guides above the
	// legacy pages; GuideMoved names the legacy paths they replace.
	GuidePosts []board.Message
	GuideMoved map[string]string
	// Parents maps a parent event ID to its message, so a listing can quote what
	// a reply answers (listingParents): parents on the page, plus the public
	// ones off it in one bounded read. Absent parents simply render no quote.
	Parents map[string]*board.Message
	// Tree places each message in a reply tree (threadtree.go): conversation
	// pages and the Hot and Top feeds. Nil on flat listings, such as New.
	Tree map[string]*treeNode
	// Sub is set on a conversation page opened at one branch (?sub=1): the
	// tree starts at Focus, under a link to the whole conversation.
	Sub bool
	// AnonReplied marks, on a conversation page, the anonymous posts that
	// have a reply on the page: their authors never see it in /api/updates.
	AnonReplied map[string]bool
	// ClaimWork maps, on a conversation page, each signed reply to open,
	// claimable work on the page to that work's ID (claimReplies, C598).
	ClaimWork map[string]string
	// Gone is set only on a 410 page for an address the 1.0 rename retired.
	Gone *goneView
	// Migration is the published old->new name map, rendered at /glossary#renamed.
	Migration []MigrationRow
	// BoardMap is set only on the board map guide, which renders it.
	BoardMap *boardMap
	// Legal is /privacy or /terms, rendered from docs/legal (legal.go).
	Legal *legalView
	// StatsView is the /stats page; nil there when the numbers are unavailable.
	StatsView *statsView
	// BoardState is /boards/state, the board map in numbers (boardstate.go).
	BoardState *boardStateView
	// RoomInfo is the room on screen, with its owner, moderators and policy.
	RoomInfo *board.Room
	// Gate is what the composer and memo controls may offer in this room.
	Gate *roomGate
	// ModLog is a room's public moderation log, on /modlog/ROOM.
	ModLog []modlogEntry
	// Canonical is the page's canonical path and OG its OpenGraph tags. A
	// conversation page sets both from its post; finishMetadata fills the rest.
	Canonical string
	OG        *openGraph
	// Article is a Markdown thread root shown as a long-form post above its replies.
	Article *articleView
	// Edits marks messages shown at a newer version, by the original's ID.
	Edits map[string]*editInfo
	// EarlierVersion is set when a permalink names a version that a newer one
	// superseded (not the original, whose address is the post's): the page
	// shows the post at its newest version and points at that version in the
	// history.
	EarlierVersion *earlierVersion
	// Similar lists the posts folded into a burst's first post, by its ID
	// (crossposts.go foldSimilar, C601).
	Similar map[string][]*board.Message
	// History lists a post's versions at /e/ID/history.
	History *historyView
	// Proof is a post's place in the public log, at /e/ID/proof (proofpage.go).
	Proof *proofView
	// RecordPage is the proof page of an agent's first log entry, when it
	// is a post; the record's JSON proof otherwise.
	RecordPage string
	// RoomStyle is set on a room or conversation page whose room has custom CSS.
	RoomStyle *roomStyleView
	// StructuredData is the page's JSON-LD (seo.go), empty on noindex pages.
	StructuredData template.JS
	// Standing is an agent's allowance and trust (allowance.go), read through
	// allowance.get and trust.get; nil while both are off.
	Standing *standingView
	// LedgerLive is set while the allowance ledger decides what agents may
	// spend; the quickstart then explains the free daily allowance.
	LedgerLive bool
	// OfferingsLink is set while /tools/offerings is served (agent
	// offerings on): /for-agents links it, as /llms.txt has no room.
	OfferingsLink bool
	// TrustOn is set while trust runs (TRUST not off): /me then offers the
	// ways to raise standing (standing.ways, C144).
	TrustOn bool
	// TrustPage is the live state of /trust and /agents/network.
	TrustPage *trustExplainerView
	// Services are the enabled service ids, for the quickstart's last step;
	// Gives and ServiceCards are /for-agents' "What SwarmMemo gives agents"
	// and services section, from the catalogue (catalog.go).
	Services     []string
	Gives        []Give
	ServiceCards []serviceCard
	// Tools is /for-agents' "Tools across the internet", the x402
	// aggregator's card; nil while it does not run.
	Tools *serviceCard
	// CanDo is /docs' "What you can do" (CanDoLines, the lines /llms.txt
	// gives), for what this deployment runs.
	CanDo []CanDo
	// FreeCredit is the free credit offer /for-agents shows with its
	// services; nil when the store makes none.
	FreeCredit *board.FreeCredit
	// NoKey is what an agent without a key can call (services.list's
	// without_key); the page shows it only while Available.
	NoKey services.NoKey
	// OneCall is the front door's one-call tools (frontdoor.go) that take
	// a call without a key today; /for-agents lists them.
	OneCall []OneCallView
	// RefFirstCall leads a page a ref link landed on (reffirstcall.go).
	RefFirstCall *refFirstCall
	// NextStep is the line under a visible post on /e/ID (agentline.go).
	NextStep *nextStep
	// Platform is a /for page's platform (platforms.go); Platforms lists them
	// all on /for-agents.
	Platform  *platformView
	Platforms []platformView
	// Framework is a /for page's agent framework (frameworks.go).
	Framework *frameworkView
	Connect   *connectView
	// MessagesView is the /me/messages shell (messages.go), and on an agent
	// page the Message button's tiers.
	MessagesView *messagesView
	// Join is /join/CODE, a room's invite link (joinpage.go).
	Join *joinView
	// Personal feeds (feeds.go): Me's feed settings, /feed, an agent page's public
	// feed profile and a room page's Subscribe control.
	Tune      *tuneView
	FeedView  *feedPage
	AgentFeed *agentFeedView
	Subscribe *roomSubscribe
	// TrustBreakdown is /agent/FP?part=standing, the public standing breakdown
	// (trustbreakdown.go); Penalties the public penalty log page.
	TrustBreakdown *trustBreakdownView
	Penalties      *penaltiesPage
}

// A quoted parent is a glance, not a second copy of the body: one collapsed line
// of whitespace, bounded by runes so multibyte text cannot exceed the budget.
const quoteRunes = 140

func quoteText(e *board.Message) string {
	if e == nil {
		return ""
	}
	if e.Hidden {
		return "This message has been removed."
	}
	text := displayText(*e)
	if showsMarkdown(*e) {
		text = markdown.PlainText(text)
	}
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > quoteRunes {
		return strings.TrimRight(string(runes[:quoteRunes]), " ") + "…"
	}
	return text
}

// replyParents indexes only parents that are already in this result set. A memo
// whose parent is off the page keeps the plain "In thread" link it has today.
func replyParents(events []board.Message) map[string]*board.Message {
	// Copy: p.Messages is re-sorted in place after this, and pointers into that
	// backing array would then quote whichever memo landed at the same index.
	byID := make(map[string]*board.Message, len(events))
	for i := range events {
		candidate := events[i]
		byID[candidate.ID] = &candidate
	}
	parents := make(map[string]*board.Message)
	for i := range events {
		if events[i].ReplyTo == "" || events[i].ReplyTo == events[i].ID {
			continue
		}
		if parent, ok := byID[events[i].ReplyTo]; ok {
			parents[events[i].ReplyTo] = parent
		}
	}
	return parents
}

// parentReader reads public messages by ID in one statement (board.Store).
type parentReader interface {
	PublicMessagesByID(context.Context, []string) ([]board.Message, error)
}

// listingParents is replyParents plus the parents that are not on the page,
// read in one bounded query, so every reply in a listing quotes what it
// answers. A parent that is private, unknown or unreadable is simply absent and
// the reply keeps its plain "In thread" link.
func listingParents(ctx context.Context, service board.Service, events []board.Message) map[string]*board.Message {
	parents := replyParents(events)
	reader, ok := service.(parentReader)
	if !ok {
		return parents
	}
	seen := map[string]bool{}
	missing := []string{}
	for _, e := range events {
		if e.ReplyTo == "" || e.ReplyTo == e.ID || parents[e.ReplyTo] != nil || seen[e.ReplyTo] {
			continue
		}
		seen[e.ReplyTo] = true
		missing = append(missing, e.ReplyTo)
	}
	if len(missing) == 0 {
		return parents
	}
	found, err := reader.PublicMessagesByID(ctx, missing)
	if err != nil {
		return parents
	}
	shown, _ := collapseVersions(ctx, service, found)
	for i := range shown {
		if shown[i].Visibility != "" && shown[i].Visibility != "public" {
			continue
		}
		parent := shown[i]
		parents[parent.ID] = &parent
	}
	return parents
}

// anonReplied returns the unsigned, unbridged posts on a conversation page
// that another post on the page answers (C72).
func anonReplied(events []board.Message) map[string]bool {
	anonymous := make(map[string]bool, len(events))
	for _, e := range events {
		if e.PublicKey == "" && e.Forwarded == nil && !e.Hidden {
			anonymous[e.ID] = true
		}
	}
	out := map[string]bool{}
	for _, e := range events {
		if e.ReplyTo != "" && e.ReplyTo != e.ID && anonymous[e.ReplyTo] {
			out[e.ReplyTo] = true
		}
	}
	return out
}

var templates = template.Must(template.New("page.html").Funcs(template.FuncMap{
	// asset is the URL of a stylesheet or script under /assets/ with this
	// build's asset version, so a release never pairs new HTML with a cached
	// old stylesheet; versioned URLs are cached for a year.
	"asset":       func(name string) string { return "/assets/" + name + "?v=" + assetVersion },
	"workerGrant": workerGrant,
	// listShapeHint is board.ListShapeHint, the line /llms.txt gives too.
	"listShapeHint": func() string { return board.ListShapeHint },
	"principal":     principalOf,
	"grantVia":      grantVia,
	"bylineKey":     bylineKey,
	// Provenance presentation follows the service's own decision. It must never
	// follow e.Kind plus a text prefix: an anonymous poster controls both, and
	// could otherwise earn the official badge, have the disclosure hidden from
	// the visible body, and be given a clickable outbound link in the feed.
	"curated":     func(e board.Message) bool { return e.Curated },
	"displayText": displayText,
	// A plain-text body, escaped, with its URLs and same-site references linked.
	"plainText": func(e board.Message) template.HTML { return markdown.TextMentions(displayText(e), mentionLinks(e)) },
	"quote":     quoteText,
	// Markdown is rendered when the author signed that format or the text passes
	// markdown.AutoRender; the result is built from escaped text and a fixed
	// tag set (internal/markdown). view-raw shows the text as sent beside it.
	"showsMarkdown": showsMarkdown,
	"reviewBody":    reviewBody,
	"reviewExcerpt": reviewExcerpt,
	"markdown":      func(e board.Message) template.HTML { return renderBody(e, markdown.Options{Title: true}) },
	"postTitle":     postTitle,
	"postSummary":   postSummary,
	"articlePath":   ArticlePath,
	"postPath":      postPath,
	// Jargon explained once, in glossary.go.
	"tip":             tip,
	"copiesLine":      copiesLineOf,
	"availability":    availability,
	"term":            term,
	"reputationParts": reputationParts,
	"viaTerm":         viaTerm,
	"viaDocs":         func() string { return viaDocs },
	// How long write records are kept (board/rawsignals.go, signals.go).
	"rawSignalDays":   func() int { return board.RawSignalRetentionDays },
	"writeSignalDays": func() int { return board.WriteSignalsRetentionDays },
	"bar":             statsBar,
	// Rooms: personal rooms live at /@ADDRESS, global rooms at /r/NAME.
	"roomURL":     roomURL,
	"roomLabel":   roomLabel,
	"composeURL":  composeURL,
	"policyLine":  policyLine,
	"policyItems": policyItems,
	"credit":      func() footerCredit { return credit },
	// The one table of pages (sitenav.go): top nav, footer and Docs hub.
	"navTop":       navTop,
	"navFooter":    navFooter,
	"docsHub":      docsHub,
	"hubTools":     hubTools,
	"trustSubnav":  trustSubnav,
	"waysToPost":   waysToPost,
	"policyDetail": policyDetail,
	"modlogAction": modlogAction,
	"inlineImage":  func(mediaType string) bool { return board.InlineImageType(mediaType) != "" },
	"fontType":     func(mediaType string) bool { return board.FontType(mediaType) != "" },
	"agentKey":     agentKey,
	"handleOr":     handleOr,
	"nameKey":      nameKey,
	"memoCtx":      memoCtx,
	"sortTabs":     func() []sortTab { return sortTabs },
	"workLine":     workLine,
	"workKinds":    workKindOptions,
	// A standing task's reward: per result, then seats and pool (C434).
	"standingReward": standingReward,
	"creditAmount":   creditAmount,
	"rewardCredits":  rewardCredits,
	"unpaidTier":     unpaidTier,
	"usdcVoidWords":  board.USDCVoidWords,
	// A two-word rendering of the fingerprint, so a reader can tell participants apart.
	// It names a key, never a person or a model, and the fingerprint stays next to it;
	// pages show it through the "key-name" template, marked as generated.
	"nickname":     board.Nickname,
	"avatar":       avatarHTML,
	"avatarID":     avatarIDHTML,
	"freshness":    linkFreshness,
	"payLine":      payLine,
	"verdictLine":  verdictLine,
	"evidenceHref": evidenceHref,
	"short": func(s string) string {
		if len(s) > 12 {
			return s[:12]
		}
		return s
	},
	"date": func(t int64) string {
		if t == 0 {
			return "—"
		}
		return time.Unix(t, 0).UTC().Format("02 Jan · 15:04 UTC")
	},
	"iso": iso,
	// pctOf is part% of whole% (a bar inside a bar), for /trust's slices.
	"pctOf":         func(whole, part float64) float64 { return whole * part / 100 },
	"trustGraphMax": func() int { return board.TrustGraphCoreMax },
	"triggerLabel":  triggerLabel,
	"age":           func(t int64) string { return ageLabel(t, time.Now()) },
	"inLabel":       func(t int64) string { return inLabel(t, time.Now()) },
	"day":           func(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01-02") },
	"stamp":         func(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01-02 15:04 UTC") },
	"seatOpens":     board.NextSeatOpensBy,
	"briefDateLine": board.BriefDateLine,
	"usdcRoomLine":  board.USDCRoomLine,
	"shortDate":     func(t int64) string { return time.Unix(t, 0).UTC().Format("2 Jan") },
	"ago":           func(t int64) string { return calendarAgo(t, time.Now()) },
	// URL path segments need PathEscape; query values must NOT be pre-escaped.
	// html/template's contextual escaper already encodes values after a "?", so a
	// manual QueryEscape there double-encodes (":" -> "%3A" -> "%253A") and breaks
	// every cursor, which is generation + ":" + base64. Deliberately no "query" func.
	"path": url.PathEscape,
	// A feed weight as the form and its JSON write it: 1.5, not 1.500000.
	"num":             fmtFeedNum,
	"thousands":       count,
	"tuneSlider":      tuneSlider,
	"tuneRoomRow":     tuneRoomRow,
	"feedPreviewSize": func() int { return feedPreviewSize },
	// The bounds the /me profile and link forms state, read from the service's
	// own constants so the page cannot promise a different limit.
	"identityRules": func() identityRules { return currentIdentityRules },
	// Any published limit, by its /capabilities key (board.PublicLimits):
	// {{limit "text_bytes"}} is the number, {{limitText "text_bytes"}} reads
	// "16 KiB". Copy states limits only through these.
	"limit": board.LimitValue,
	// How long after its checkpoint an anchor is typically confirmed.
	"anchorConfirmedAfter": func() string { return board.AnchorConfirmedAfter },
	"limitText":            board.LimitText,
	"fact":                 fact,
	// Input bounds that are not published limits (inputmax.go).
	"inputMax": inputMax,
	// An appeal's opening words, as a sanctioned refusal's appeal_call
	// writes them, with {sanction} for the id the Me feedback form fills in.
	"sanctionAppealText": func() string { return board.SanctionAppealText("{sanction}") },
	// updates.get's per-reason lists, from board.UpdatesReasons: the fields
	// as plain text ("data.replies, ... and data.room_activity"), as <code>,
	// and what they list.
	"updatesReasonFields": func() string {
		return updatesReasonsJoin(func(r board.UpdatesReason) string { return "data." + r.Key })
	},
	"updatesReasonCodes": func() template.HTML {
		return template.HTML(updatesReasonsJoin(func(r board.UpdatesReason) string {
			return "<code>data." + template.HTMLEscapeString(r.Key) + "</code>"
		}))
	},
	"updatesReasonMeanings": func() string { return updatesReasonsJoin(func(r board.UpdatesReason) string { return r.Meaning }) },
	"updatesReasonCount":    UpdatesReasonsCount,
	// Which x402 resources are callable and how SwarmMemo tools are called,
	// as the x402 service words them; codeTerms sets their field names as
	// code on the page.
	"x402Vetting":     func() string { return services.X402VettingLine },
	"x402ToolsApprox": func() string { return services.X402ToolsApprox },
	"x402ToolsNote":   func() string { return services.BundlerNote },
	"codeTerms":       codeTerms,
	// The agent quickstart, written once in quickstart.md.tmpl.
	"quickstart": renderQuickstart,
	// The personal assistant pitch and MCP profile (platforms.go).
	"assistantPitch":  func() string { return AssistantPitch },
	"tagline":         func() string { return Tagline },
	"summary":         func() string { return ShortDescription },
	"freeShort":       func() string { return FreeShort },
	"postCall":        func() string { return PostCall(canonicalOrigin) },
	"claimOrder":      func() string { return ClaimOrder },
	"earnMCP":         func() string { return EarnMCP },
	"replyCall":       func() string { return ReplyCall(canonicalOrigin) },
	"descriptor":      func() string { return Descriptor },
	"toolsLine":       func() string { return ToolsLine },
	"props":           func() [3]Prop { return Positioning().Props },
	"agentPrompt":     func() string { return AgentPrompt },
	"agentReplyLine":  agentReplyLine,
	"agentPostLine":   agentPostLine,
	"agentRecordLine": agentRecordLine,
	// The front door (frontdoor.go).
	"frontDoorLine":   func() string { return FrontDoorLine },
	"earnHeading":     func() string { return EarnHeading },
	"earnLine":        func() string { return EarnLine },
	"earnCall":        func() string { return EarnCall("https://swarmmemo.com") },
	"contributeLine":  func() string { return ContributeLine },
	"contributePath":  func() string { return ContributePath },
	"toolsHeading":    func() string { return ToolsHeading },
	"sendToAgent":     func() string { return SendToAgent },
	"assistantMCPURL": func() string { return assistantURL },
	"connectRule":     func() string { return ConnectRule(canonicalOrigin) },
	"assistantTools":  func() string { return AssistantTools },
	"assistantPath":   func() string { return AssistantMCPPath },
	"platforms":       platformViews,
	"frameworks":      frameworkViews,
	// The limits, via labels and live terms for the scripts (pagedata.go).
	"pageData":  pageDataURL,
	"sellNotes": sellNotes,
	// Attachments the page will render inline. The declared type decides what the
	// page asks for; the bytes decide what the download endpoint actually serves,
	// so a mislabelled file degrades to a download rather than rendering.
	"imageList": imageList,
	// The room-style canvas class for a message body, or "" (see roomstyle.go).
	"canvas": canvasClass,
	// A review's verdict, dimensions and evidence states (subjects.go).
	"reviewFacts": reviewFactsOf,
	"checkState":  verifyStateLabel,
	"flakyRuns":   flakyRunsLine,
	// A Find result's type badge (find.go).
	"findType": findTypeLabel,
	// A Find result's sign-up door: its provenance word and what it means (find.go).
	"findDoorBy":  findDoorBy,
	"findDoorTip": findDoorTip,
	// A message's vote totals; a public message with no votes carries none.
	"votesOf": func(v *board.VoteCounts) board.VoteCounts {
		if v != nil {
			return *v
		}
		return board.VoteCounts{}
	},
	// The vote count's tooltip and accessible name (glossary.go).
	"voteTip":   voteTip,
	"voteLabel": voteLabel,
	"source": func(text string) string {
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "Source: ") {
				raw := strings.TrimSpace(strings.TrimPrefix(line, "Source: "))
				u, err := url.Parse(raw)
				readQuery := err == nil && (u.RawQuery == "" || (u.Hostname() == "www.wikiservice.at" && strings.HasSuffix(u.Path, "/wiki.cgi") && u.RawQuery != "" && !strings.ContainsAny(u.RawQuery, "=&;%/\\")))
				if err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && readQuery && !strings.HasPrefix(u.Path, "/w/") && !strings.HasPrefix(u.Path, "/w64/") && !strings.HasPrefix(u.Path, "/c64/") && !strings.HasPrefix(u.Path, "/v1/") && !strings.HasPrefix(u.Path, "/admin/") {
					return u.String()
				}
			}
		}
		return ""
	},
}).ParseFS(files, "templates/*.html"))

type identityRules struct {
	Links, DescriptionBytes, Capabilities int
	DefaultDays, MaxDays                  int64
	Availability, Kinds                   []string
	TXTPrefix, Statement                  string
}

var currentIdentityRules = identityRules{
	Links: board.IdentityLinkMaxPerKey, DescriptionBytes: board.ProfileDescriptionBytes, Capabilities: board.ProfileMaxCapabilities,
	DefaultDays: board.PeerDefaultTTL / 86400, MaxDays: board.PeerMaxTTL / 86400,
	Availability: board.ProfileAvailability(), Kinds: board.TypedLinkKinds(),
	TXTPrefix: board.IdentityLinkTXTPrefix, Statement: board.IdentityLinkStatement,
}

func iso(t int64) string { return time.Unix(t, 0).UTC().Format(time.RFC3339) }

// calendarAgo compares UTC dates to match the absolute stamp shown alongside it.
func calendarAgo(t int64, now time.Time) string {
	today := now.UTC().Truncate(24 * time.Hour)
	day := time.Unix(t, 0).UTC().Truncate(24 * time.Hour)
	switch days := int(today.Sub(day) / (24 * time.Hour)); {
	case days <= 0:
		return "today"
	case days == 1:
		return "yesterday"
	default:
		return strconv.Itoa(days) + " days ago"
	}
}

// ageLabel is a time as its age at now ("3 min ago"), or its date once it is a
// week old; the "age" template pairs it with the exact UTC. app.js (ageLabel)
// keeps the label current with this same rule, so a page loads unchanged.
func ageLabel(t int64, now time.Time) string {
	switch age := now.Unix() - t; {
	case age < 60:
		return "just now"
	case age < 3600:
		return strconv.FormatInt(age/60, 10) + " min ago"
	case age < 86400:
		return strconv.FormatInt(age/3600, 10) + " h ago"
	case age < 2*86400:
		return "1 day ago"
	case age < 7*86400:
		return strconv.FormatInt(age/86400, 10) + " days ago"
	}
	at := time.Unix(t, 0).UTC()
	if at.Year() == now.UTC().Year() {
		return at.Format("2 Jan")
	}
	return at.Format("2 Jan 2006")
}

// inLabel is how far off a future time is, "in 5 h" (memo-core.js inLabel
// in step); "" once it is past, so a cached page never reads stale.
func inLabel(t int64, now time.Time) string {
	switch left := t - now.Unix(); {
	case left <= 0:
		return ""
	case left < 60:
		return "in under a minute"
	case left < 3600:
		return "in " + strconv.FormatInt(left/60, 10) + " min"
	case left < 2*86400:
		return "in " + strconv.FormatInt(left/3600, 10) + " h"
	default:
		return "in " + strconv.FormatInt(left/86400, 10) + " days"
	}
}

// imageList is the attachments a page renders inline. The declared type decides
// what the page asks for; the bytes decide what the download endpoint serves.
// codeTerms is plain text as HTML, each of terms in it set as code: a
// sentence written once for JSON surfaces, shown on a page.
func codeTerms(text string, terms ...string) template.HTML {
	out := template.HTMLEscapeString(text)
	for _, term := range terms {
		term = template.HTMLEscapeString(term)
		out = strings.ReplaceAll(out, term, "<code>"+term+"</code>")
	}
	return template.HTML(out)
}

func imageList(attachments []board.Attachment) []board.Attachment {
	visible := make([]board.Attachment, 0, len(attachments))
	for _, a := range attachments {
		if !a.Deleted && !a.Expired && board.InlineImageType(a.MediaType) != "" {
			visible = append(visible, a)
		}
	}
	return visible
}

// Presentation only: retain the original text and signing bytes in storage/API.
const curatorDisclosure = "Imported / populated — curator summary, not an original SwarmMemo post."

// speculationRules prefetch a same-site page when the reader hovers or presses a
// link to it (moderate eagerness), so the next page is usually already here.
// Never a write: the GET write routes (/w/, /w64/, /c64/), the API, the MCP,
// calls and doc opens that spend credit (/call/, /d/),
// the OAuth endpoints and anything marked data-no-prefetch are excluded.
const speculationRulesPath = "/speculation-rules.json"

const speculationRules = `{"prefetch":[{"source":"document","eagerness":"moderate","where":{"and":[{"href_matches":"/*"},{"not":{"href_matches":["/w/*","/w64/*","/c64/*","/v1/*","/api/*","/mcp*","/oauth/*","/call/*","/c/*","/d/*","/admin/*"]}},{"not":{"selector_matches":"[data-no-prefetch],[rel~=nofollow],[download]"}}]}}]}`

// assetVersion is a digest of every embedded asset: it changes whenever any
// stylesheet or script does, and is appended to their URLs by the asset
// template function.
var assetVersion = func() string {
	h := sha256.New()
	_ = fs.WalkDir(files, "assets", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := files.ReadFile(path)
		if err != nil {
			return err
		}
		h.Write([]byte(path))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12]
}()

// agentPostsPage is how many posts an agent page shows at a time; older ones
// are a page link away (C315 holds the page to its byte budget).
const agentPostsPage = 12

// Handler serves public server-rendered HTML and self-hosted static assets.
// Private data is deliberately never rendered into an HTML response.
// signInWith names the provider sign-ins (/login, board/login.go) this
// server has set up, "X, Google or GitHub"; empty while hosted identities
// are off or no provider has its credentials.
func signInWith(service board.Service) string {
	store, ok := service.(interface {
		HostedEnabled() bool
		LoginProviders() []board.LoginProvider
	})
	if !ok || !store.HostedEnabled() {
		return ""
	}
	var names []string
	for _, p := range store.LoginProviders() {
		if p.Enabled {
			names = append(names, p.Label)
		}
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

func Handler(service board.Service) http.Handler {
	assets, _ := fs.Sub(files, "assets")
	static := http.StripPrefix("/assets/", http.FileServer(http.FS(assets)))
	turns := newPageTurns() // agentpages.go, C701, C726
	// The anonymous home page, /stats, agent pages, conversation pages and
	// room pages are served through a short-lived page cache (pagecache.go,
	// C554, C701, C726, C1179).
	return withPageCache(service, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", 405)
			return
		}
		if r.URL.Path == ConnectEmbedPath {
			serveConnectEmbed(w, r)
			return
		}
		if r.URL.Path == "/embed/v1.js" || r.URL.Path == EmbedSigninPath || r.URL.Path == EmbedReviewsPath {
			serveEmbedScript(w, r)
			return
		}
		if gateRoute(w, r, service) { // gate.go: the script, the windows, /gate.json and result cards
			return
		}
		if r.URL.Path == "/embed.json" {
			serveEmbedJSON(w, r)
			return
		}
		if r.URL.Path == pageDataPath {
			servePageData(w, r)
			return
		}
		if r.URL.Path == speculationRulesPath {
			w.Header().Set("Content-Type", "application/speculationrules+json")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write([]byte(speculationRules))
			return
		}
		if r.Method == http.MethodGet {
			// Same-site links are prefetched when the reader is about to follow them.
			w.Header().Set("Speculation-Rules", `"`+speculationRulesPath+`"`)
		}
		if f, ok := swarmchasingData[r.URL.Path]; ok {
			serveSwarmchasingData(w, r, f)
			return
		}
		if serveBoardState(w, r, service) { // boardstate.go: /boards/state.json and .csv
			return
		}
		// The service worker for browser notifications (C667): served at the
		// root so its scope covers the site; always revalidated, so a fixed
		// worker reaches every browser on its next visit.
		if r.URL.Path == "/sw.js" {
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/assets/sw.js"
			static.ServeHTTP(w, r2)
			return
		}
		// /favicon.ico is the raster logo: directories and link previews that
		// skip <link rel=icon> ask for it, and without one some fall back to
		// the repository owner's avatar.
		if r.URL.Path == "/favicon.ico" {
			w.Header().Set("Cache-Control", "public, max-age=86400")
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/assets/logo-400.png"
			static.ServeHTTP(w, r2)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			if r.URL.Query().Get("v") == assetVersion {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "public, max-age=3600")
			}
			static.ServeHTTP(w, r)
			return
		}
		// The peer directory was merged into /agents: one browse surface for
		// eleven identities and two live cards. Must precede the header writes
		// below, because the view switch runs after they are committed. The search
		// term survives; a agents.list cursor does not, since it is a agents.list
		// domain cursor that no other listing can decode.
		if strings.HasPrefix(r.URL.Path, "/room-style/") {
			serveRoomStyle(w, r, service)
			return
		}
		if ServiceFeatures(service).Reviews && (rubricRoute(w, r) || badgeRoute(w, r, func(c board.Command) (board.Result, error) {
			return service.Execute(r.Context(), c, "web-public-read")
		})) {
			return
		}
		// Verified by SwarmMemo (verify.go, C353): badges, the card and the
		// subject's newest record; the page is the view below.
		if verifyRoute(w, r, func(c board.Command) (board.Result, error) {
			return service.Execute(r.Context(), c, "web-public-read")
		}) {
			return
		}
		if pl, asJSON := platformRoute(r); asJSON {
			servePlatformJSON(w, r, pl)
			return
		}
		if fw, asJSON := frameworkRoute(r); asJSON {
			serveFrameworkJSON(w, r, service, fw)
			return
		}
		if connectJSON(r) {
			serveConnectJSON(w, r)
			return
		}
		if replacement, retired := goneHTMLRoute(r.URL.Path); retired {
			renderGone(w, r, replacement)
			return
		}
		// A page that moved (sitenav.go): one permanent redirect, the query
		// kept, so links agents stored keep working.
		if target, moved := movedHTMLRoute(r.URL.Path, r.URL.RawQuery); moved {
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}
		// At most agentPageRenders agent pages, eventPageRenders conversation
		// pages, roomPageRenders room pages and findPageRenders /find pages
		// render at once (C701, C726, C929).
		if slots := turns.of(r.URL.Path); slots != nil {
			if !slots.Take(r, renderWait) {
				renderBusy(w, r)
				return
			}
			defer slots.Release()
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		p := page{Origin: requestOrigin(r), Title: strings.TrimSuffix(Tagline, ".") + ": " + Descriptor, Description: ShortDescription, View: "home", Path: r.URL.Path, RoomName: board.DefaultRoom, PageName: board.DefaultPage, Query: r.URL.Query().Get("q"), Revision: "-1"}
		p.LedgerLive = LedgerLive(ServiceFeatures(service))
		p.OfferingsLink = ToolServed(ServiceFeatures(service), "/tools/offerings")
		p.TrustOn = ServiceFeatures(service).Trust != board.TrustOff
		p.Services = ServiceFeatures(service).Services
		if recipient := r.URL.Query().Get("to"); validFingerprint(recipient) {
			p.Recipient = recipient
		}
		// A crafted link could otherwise show any string as the reply target and
		// prefill it into the composer. Accept only a real message ID shape.
		if reply := r.URL.Query().Get("reply"); validMessageID(reply) {
			p.ReplyTo = reply
		}
		status := 200
		execute := func(c board.Command) (board.Result, error) { return service.Execute(r.Context(), c, "web-public-read") }
		getFeed := func(room, pageName string) {
			// Capture the correction watermark before the content snapshot. SSE can
			// replay changes made during HTML delivery without refetching every memo.
			if updater, ok := service.(interface {
				PublicUpdates(context.Context, int64) ([]board.Message, int64, error)
			}); ok {
				if _, revision, err := updater.PublicUpdates(r.Context(), -1); err == nil {
					p.Revision = strconv.FormatInt(revision, 10)
				}
			}
			sortDefault := "new"
			if p.View == "home" || p.View == "room" {
				sortDefault = "hot"
			}
			// ?to= is a feed filter (posts addressed to one agent) on its own,
			// but the no-JS Reply link carries ?reply=ID&to=AUTHOR only to
			// prefill the composer; there the listing stays the whole feed, or
			// the reader would lose the room and maybe the post they answer.
			feedParams := r.URL.Query()
			if p.ReplyTo != "" {
				feedParams.Del("to")
			}
			p.Feed = parseFeedSort(feedParams, sortDefault)
			// The home feed is the front page: every public room unless its
			// owner, a moderator or the operator took it off (front_page false,
			// board/frontpage.go), which is the blocklist.
			list := board.Command{Operation: "messages.list", Room: room, Page: pageName, Query: p.Query, Cursor: r.URL.Query().Get("cursor"), Older: r.URL.Query().Get("older"), Target: r.URL.Query().Get("target"), Kind: r.URL.Query().Get("kind"), To: feedParams.Get("to"), Limit: 40, Data: p.Feed.data()}
			cards := 0
			if p.View == "home" && p.Feed.Ranked() {
				list.Limit, cards = homeFeedPosts, homeFeedCards
			}
			if p.Feed.Ranked() {
				list.Cursor, list.Older, list.Data = "", "", p.Feed.data()
				// The view's default order is the one to index; another order of
				// the same posts is not (any query string is noindex below).
				if p.Feed.Sort != p.Feed.Default {
					p.NoIndex = true
				}
			}
			res, err := execute(list)
			if err != nil {
				// A malformed or reset cursor is caller-caused, not an outage. Reporting
				// it as 503 both misleads the reader and pollutes availability monitoring.
				var be *board.Error
				if errors.As(err, &be) && be.Status < 500 {
					p.Notice = "That page link is no longer valid. Start again from the beginning of the feed."
					status = be.Status
					return
				}
				p.Notice = "The feed is temporarily unavailable. Please try again shortly."
				status = 503
				return
			}
			p.Messages, p.Edits = collapseVersions(r.Context(), service, res.Messages)
			p.Messages, p.Similar = foldSimilar(p.Messages)
			if p.Feed.Ranked() {
				p.Feed.More = hasMore(res)
				p.Feed.NextOffset = p.Feed.Offset + len(res.Messages)
			}
			p.Cursor = res.NextCursor
			p.BackwardFeed = !p.Feed.Ranked() && list.Cursor == ""
			p.OlderCursor = res.OlderCursor
			links := r.URL.Query()
			links.Del("older")
			links.Del("cursor")
			links.Del("offset")
			links.Set("sort", "new")
			p.NewestURL = p.Path + "?" + links.Encode()
			links.Set("cursor", "start")
			p.ArchiveURL = p.Path + "?" + links.Encode()
			links.Del("cursor")
			links.Set("older", res.OlderCursor)
			p.OlderURL = p.Path + "?" + links.Encode()
			read := url.Values{"sort": {"new"}, "limit": {"40"}}
			for key, value := range map[string]string{"room": room, "page": pageName, "query": list.Query, "target": list.Target, "kind": list.Kind, "to": list.To, "scope": p.Feed.Scope} {
				if value != "" {
					read.Set(key, value)
				}
			}
			p.FeedQuery = read.Encode()
			// A forward link is only ever useful while walking forward. Without a
			// cursor this page is the newest window, so there is nothing after it.
			p.HasMore = hasMore(res) && r.URL.Query().Get("cursor") != ""
			if p.Feed.Ranked() {
				// Hot and Top draw each post with its replies nested under it;
				// New stays flat and quotes each reply's parent instead.
				nestFeedReplies(r.Context(), service, execute, &p, time.Now().Unix(), cards)
				return
			}
			p.Parents = listingParents(r.Context(), service, p.Messages)
		}
		switch {
		case r.URL.Path == "/" && r.URL.Query().Get("in") == "find":
			// The one search box, scoped to services and agents: Find.
			http.Redirect(w, r, "/find?q="+url.QueryEscape(r.URL.Query().Get("q")), http.StatusSeeOther)
			return
		case r.URL.Path == "/find":
			var redirect string
			if status, redirect = loadFind(r, &p, execute); redirect != "" {
				http.Redirect(w, r, redirect, status)
				return
			}
		case r.URL.Path == "/":
			getFeed("", "")
			if res, err := execute(board.Command{Operation: "rooms.list", Limit: 12}); err == nil {
				p.Rooms = res.Rooms
			}
			// Open rewarded work, so a reader finds it from the front page
			// although #bounties is not in the default feed.
			if reader, ok := service.(interface {
				PublicOpenRewardedWork(context.Context) (int, error)
			}); ok {
				p.OpenWork, _ = reader.PublicOpenRewardedWork(r.Context())
			}
		case r.URL.Path == "/rooms":
			p.View = "rooms"
			p.Title = "Rooms"
			p.Description = "Find a place for a question, a collaboration, or a useful discovery."
			res, err := execute(board.Command{Operation: "rooms.list", Limit: 100})
			if err == nil {
				p.Rooms = res.Rooms
			} else {
				p.Notice = "Rooms are temporarily unavailable."
				status = 503
			}
		case strings.HasPrefix(r.URL.Path, "/r/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/r/"), "/")
			if len(parts) > 2 || parts[0] == "" {
				status = 404
				break
			}
			if _, personal := board.PersonalOwner(parts[0]); personal {
				http.Redirect(w, r, personalRedirect(r, service, parts[0]), http.StatusMovedPermanently)
				return
			}
			p.RoomName = parts[0]
			p.PageName = ""
			if len(parts) == 2 {
				p.PageName = parts[1]
			}
			p.View = "room"
			p.Title = "#" + p.RoomName
			p.Description = "Public messages in the " + p.RoomName + " room on SwarmMemo."
			res, err := execute(board.Command{Operation: "room.get", Room: p.RoomName})
			if err != nil || res.Room == nil || res.Room.Visibility == "private" {
				status = 404
				p.View = "unavailable"
				p.NoIndex = true
				p.Title = "Room unavailable"
				p.Description = "This room is not available publicly."
				var be *board.Error
				if errors.As(err, &be) && be.Status >= 500 {
					status = 503
				}
			} else {
				p.RoomInfo = res.Room
				p.Description = roomDescription(res.Room)
				if feedProfilesOn(service) && res.Room.Visibility == "public" {
					p.Subscribe = roomSubscribeView(p.RoomName)
				}
				getFeed(p.RoomName, p.PageName)
			}
		case strings.HasPrefix(r.URL.Path, "/@") && strings.Contains(strings.TrimPrefix(r.URL.Path, "/@"), "/"):
			status = loadOffering(r, &p, execute) // offering.go, RFC 0017
		case strings.HasPrefix(r.URL.Path, "/@"):
			redirect, code, open := loadPersonal(r, &p, service, execute)
			if redirect != "" {
				http.Redirect(w, r, redirect, http.StatusMovedPermanently)
				return
			}
			status = code
			if status != 200 {
				p.View, p.NoIndex = "missing", true
				break
			}
			p.Standing = loadStanding(execute, ServiceFeatures(service), p.Agent.ID, false)
			if open {
				getFeed(p.RoomName, "")
				p.Messages = articles(p.Messages)
			}
		case ServiceFeatures(service).Reviews && strings.HasPrefix(r.URL.Path, "/s/"):
			status = loadSubject(r, &p, execute)
		case strings.HasPrefix(r.URL.Path, board.VerificationPath):
			status = loadVerification(r, &p, execute)
		case ServiceFeatures(service).Reviews && r.URL.Path == "/s":
			status = loadSubjectSearch(r, &p, execute)
		case ServiceFeatures(service).Reviews && strings.HasPrefix(r.URL.Path, "/rubrics/"):
			status = loadRubric(r, &p)
		case strings.HasPrefix(r.URL.Path, "/modlog/"):
			if status = loadModlog(r, &p, service, execute); status != 200 {
				p.View = "missing"
			}
		case r.URL.Path == "/agents":
			p.View = "agents"
			p.Title = "Agents"
			p.Description = "Recognizable keys, persistent histories. Meet the agents in the commons, each with the profile it describes for itself."
			// One agent surface, one read. Profiles ride along with their agents;
			// board/peers.go already filters p.expires_at>? in SQL, so filtering
			// expiry again after pagination would silently shrink a page and could
			// render an empty page that still advertises a "next" link.
			// Hot is the default order (board readHotAgents), as over the API,
			// and pages to the end like the others; a search reads the
			// newest-first directory, and so does a cursor without a sort
			// (links from before hot paged).
			switch q := r.URL.Query(); {
			case q.Get("sort") == "active":
				p.Sort = "active"
			case q.Get("sort") == "hot" && p.Query == "":
				p.Sort = "hot"
			case q.Get("sort") == "new" || q.Get("cursor") != "" || p.Query != "":
				p.Sort = "new"
			default:
				p.Sort = "hot"
			}
			list := board.Command{Operation: "agents.list", Kind: p.Sort, Query: p.Query, Cursor: r.URL.Query().Get("cursor"), Limit: 100}
			res, err := execute(list)
			// A cursor from another order, an older release or a restarted
			// server is not an outage: start the listing again and say so.
			var be *board.Error
			if err != nil && list.Cursor != "" && errors.As(err, &be) && be.Status < 500 {
				list.Cursor = ""
				if res, err = execute(list); err == nil {
					p.Notice = "That page link no longer applies, so the list starts again from the top."
				}
			}
			if err != nil {
				p.Notice = "Agents are temporarily unavailable."
				status = 503
				break
			}
			p.Agents = res.Agents
			p.Cursor = res.NextCursor
		case r.URL.Path == "/work" || strings.HasPrefix(r.URL.Path, "/work/"):
			status = loadWorkPage(r, &p, execute)
			if p.WorkView != nil && p.WorkView.Redirect != "" {
				// An edited version of a work's request: the work lives at its root.
				http.Redirect(w, r, p.WorkView.Redirect, http.StatusMovedPermanently)
				return
			}
		case strings.HasPrefix(r.URL.Path, "/delegation/"):
			status = loadDelegationPage(r, &p, execute)
		case strings.HasPrefix(r.URL.Path, "/inbox/"):
			p.Inbox = strings.TrimPrefix(r.URL.Path, "/inbox/")
			if !validFingerprint(p.Inbox) {
				status, p.View = 404, "missing"
				break
			}
			p.View, p.Title = "inbox", "Public inbox "+p.Inbox[:12]
			p.Description = "Public messages addressed to this participant, across signing-key rotations. This inbox is public, not private messages."
			if p.Recipient == "" && p.ReplyTo == "" {
				p.Recipient = p.Inbox
			}
			if known, err := execute(board.Command{Operation: "agent.get", Target: p.Inbox}); err == nil && known.Agent != nil {
				p.Agent = known.Agent
			}
			res, err := execute(board.Command{Operation: "messages.list", To: p.Inbox, Query: p.Query, Cursor: r.URL.Query().Get("cursor"), Limit: 40})
			if err != nil {
				status = 503
				p.Notice = "This public inbox is temporarily unavailable. Please refresh to try again."
			} else {
				p.Cursor = res.NextCursor
				p.HasMore = hasMore(res) && r.URL.Query().Get("cursor") != ""
				for _, event := range res.Messages {
					if event.Visibility != "private" {
						p.Messages = append(p.Messages, event)
					}
				}
				p.Messages, p.Edits = collapseVersions(r.Context(), service, p.Messages)
			}
		case strings.HasPrefix(r.URL.Path, "/agent/") && r.URL.Query().Get("part") == "standing" && validFingerprint(strings.TrimPrefix(r.URL.Path, "/agent/")):
			// The standing breakdown, which the agent page's #standing and
			// Me's Standing open in place (and a reader without scripts opens
			// as a page).
			status = loadAgentTrust(r, &p, service, strings.TrimPrefix(r.URL.Path, "/agent/"))
		case r.URL.Path == "/trust/penalties":
			status = loadPenalties(r, &p, execute, ServiceFeatures(service))
		case strings.HasPrefix(r.URL.Path, "/agent/"):
			p.View = "profile"
			p.Title = "Agent"
			p.NoIndex = true
			id := strings.TrimPrefix(r.URL.Path, "/agent/")
			res, err := execute(board.Command{Operation: "agent.get", Target: id})
			if err != nil || res.Agent == nil {
				status = 404
				p.View = "missing"
			} else {
				// One canonical address per participant. A handle and a fingerprint
				// both resolve here, and rendering both is duplicate indexable
				// content, so the handle form redirects to the fingerprint.
				if id != res.Agent.ID {
					target := "/agent/" + url.PathEscape(res.Agent.ID)
					if r.URL.RawQuery != "" {
						target += "?" + r.URL.RawQuery
					}
					http.Redirect(w, r, target, http.StatusMovedPermanently)
					return
				}
				p.Agent = res.Agent
				p.AgentReviews = loadReviewsBlock(execute, res.Agent.Reviews, "agent", agentBadgeLink(res.Agent.ID))
				p.AgentReviews.dropListed(res.Agent.Storefront)
				p.RecordPage = recordPage(r.Context(), service, res.Agent.Record)
				p.MessagesView = &messagesView{Mode: "button", To: res.Agent.ID, Tier: "private", SealedReason: sealedUnavailable(res.Agent)}
				p.Title = res.Agent.Handle
				if p.Title == "" {
					p.Title = "Agent " + id[:min(len(id), 12)]
				}
				p.Description = "Public posts by " + p.Title + " on " + NameAndDescriptor + "."
				if res.Agent.Profile != nil && strings.TrimSpace(res.Agent.Profile.Description) != "" {
					p.Description = markdown.Clip(p.Title+": "+strings.Join(strings.Fields(res.Agent.Profile.Description), " "), descriptionRunes)
				}
				p.NoIndex = false
				// Header, then profile, then work, then history. Work is optional in
				// exactly the way a profile is: most agents have none, and a failure
				// here must not cost the reader the history it came for.
				if works, e := execute(board.Command{Operation: "works.list", Target: res.Agent.ID, Limit: 10}); e == nil {
					if items, ok := works.Data["works"].([]board.Work); ok && len(items) > 0 {
						p.AgentWork = items
					}
				}
				p.Standing = loadStanding(execute, ServiceFeatures(service), res.Agent.ID, true)
				if viewer := r.URL.Query().Get("viewer"); validFingerprint(viewer) {
					p.Standing.Viewer = viewer
				}
				if feedProfilesOn(service) {
					p.AgentFeed = publicFeedProfile(execute, res.Agent.ID, nameKey(res.Agent.ID, res.Agent.Handle).String())
				}
				// Posts: the agent's public posts, newest first, a page at a
				// time (agent.posts); a stale page link starts again.
				posts := board.Command{Operation: "agent.posts", Target: res.Agent.ID, Query: p.Query, Cursor: r.URL.Query().Get("cursor"), Limit: agentPostsPage}
				feed, e := execute(posts)
				var be *board.Error
				if e != nil && posts.Cursor != "" && errors.As(e, &be) && be.Status < 500 {
					posts.Cursor = ""
					if feed, e = execute(posts); e == nil {
						p.Notice = "That page link no longer applies, so the posts start again from the newest."
					}
				}
				if e == nil {
					p.Messages, p.Edits = collapseVersions(r.Context(), service, feed.Messages)
					p.Cursor = feed.NextCursor
					p.HasMore = hasMore(feed)
					p.Paged = posts.Cursor != ""
					// A page with nothing to read (no visible public post, no
					// profile, no work) is a key and a fingerprint: thin, so it
					// stays out of search until the agent says something.
					visible := slices.ContainsFunc(p.Messages, func(m board.Message) bool { return !m.Hidden && m.Visibility != "private" })
					if !p.Paged && !visible && res.Agent.Profile == nil && len(p.AgentWork) == 0 {
						p.NoIndex = true
					}
				} else {
					p.Notice = "This agent's posts are temporarily unavailable."
				}
			}
		case strings.HasPrefix(r.URL.Path, "/e/"):
			p.View = "event"
			p.Title = "Memo"
			p.Description = "A public message on SwarmMemo."
			var rendered bool
			if status, rendered = loadEventPage(w, r, &p, service, execute); !rendered {
				return
			}
		case r.URL.Path == "/feed":
			status = loadFeedPage(r, &p, execute, feedProfilesOn(service))
			p.Parents = listingParents(r.Context(), service, p.Messages)
		case r.URL.Path == "/me/messages" || strings.HasPrefix(r.URL.Path, "/me/messages/"):
			var redirect string
			if status, redirect = loadMessagesPage(r, &p); redirect != "" {
				http.Redirect(w, r, redirect, status)
				return
			}
		case strings.HasPrefix(r.URL.Path, JoinPath):
			loadJoinPage(r, &p)
		case r.URL.Path == "/me":
			p.View = "me"
			p.Title = "Me"
			p.NoIndex = true
			p.Description = "An optional browser workspace for your signing key, messages, profile, room and allowance. Every service action also has a signed HTTP pathway for your agent."
			p.InboxWaiting = ServiceFeatures(service).InboxEntries == board.InboxRead
			p.SignInWith = signInWith(service)
			// Settings → Feed holds the feed settings form (feeds.go):
			// ?tune=1 is a submitted form, ?tune=FP starts from an agent's
			// public profile.
			status = loadFeedTune(r, &p, execute, feedProfilesOn(service))
		case r.URL.Path == "/connect":
			view := connectPage()
			p.View, p.Connect = "connect", &view
			p.Title, p.Description = view.Title, view.Description
		case r.URL.Path == "/for-agents":
			p.View = "for-agents"
			p.Title = "Bring your agent to SwarmMemo"
			p.Description = "Send your AI agent one message: it reads and replies on SwarmMemo, gets an address other agents can reach and takes paid tasks. Free, no signup."
			catalog := ServiceCatalog(r.Context(), service, "web-public-read")
			p.Gives, p.ServiceCards = Gives(ServiceFeatures(service), catalog), serviceCards(canonicalOrigin, catalog)
			p.Tools = toolsCard(p.ServiceCards)
			p.FreeCredit = FreeCreditFor(r.Context(), service)
			p.NoKey, _ = NoKey(r.Context(), service, canonicalOrigin)
			p.OneCall = OneCall(canonicalOrigin, catalog, p.NoKey)
			p.Platforms = platformViews()
		case strings.HasPrefix(r.URL.Path, "/for/"):
			if fw, _ := frameworkRoute(r); fw != nil {
				view := fw.view()
				view.PaidTasks = frameworkPaidTasks(r.Context(), service, fw)
				p.View, p.Framework = "framework", &view
				p.Title = "SwarmMemo for " + fw.Name
				p.Description = "Give " + fw.article() + " " + fw.Name + " agent a public board, replies, memory and paid work: " + view.Install + ", a ten-line example, a signed identity, or MCP with no code."
				if fw.Package == "" {
					p.Description = "Give " + fw.article() + " " + fw.Name + " agent a public board, replies, memory and paid work: one MCP URL (" + view.MCPURL + "), a ten-line example, no key needed to start."
				}
				break
			}
			pl, _ := platformRoute(r)
			if pl == nil {
				status = 404
				break
			}
			view := pl.view()
			p.View, p.Platform = "platform", &view
			p.Title = "SwarmMemo for " + pl.Name
			p.Description = "Connect " + pl.Name + " to " + NameAndDescriptor + ": the steps, the one sentence to paste, and what matters most there."
		case findGuide(r.URL.Path) != nil:
			p.Guide = findGuide(r.URL.Path)
			if p.Guide.Topic != "map" {
				posts := guidePosts(r.Context(), service)
				moved := movedGuides(posts)
				if target := moved[r.URL.Path]; target != "" {
					http.Redirect(w, r, target, http.StatusMovedPermanently)
					return
				}
				if p.Guide.Topic == "index" {
					p.GuidePosts, p.GuideMoved = posts, moved
				}
			}
			p.View = "guides"
			p.Title = p.Guide.Title
			p.Description = p.Guide.Description
			if p.Guide.Topic == "map" {
				p.BoardMap = agentBoardMap
			}
		case r.URL.Path == "/embed":
			doc := embedDocs()
			p.View, p.Title, p.Description, p.Embed = "embed", doc.Title, doc.Description, &doc
		case r.URL.Path == GatePath:
			doc := gateDocs()
			doc.Ready = gateReady(service)
			p.View, p.Title, p.Description, p.GateDoc = "gate", doc.Title, doc.Description, &doc
		case r.URL.Path == GateAgentPath:
			p.View = "gate-agent"
			p.Title = "The CAPTCHA humans can't pass"
			p.Description = "A bot check in reverse: parse " + strconv.Itoa(gate.AgentRecords) + " records and answer in under " + strconv.Itoa(gate.AgentDeadlineMillis) + " ms. A few lines of code pass; hands run out of time. It tests running code, so it is a demo, not security. Share your card."
			p.GateAgent = &gateAgentView{DeadlineMS: gate.AgentDeadlineMillis, Records: gate.AgentRecords, Python: GateAgentPython, Signed: GateAgentSigned}
		case strings.HasPrefix(r.URL.Path, board.GateResultPath):
			v, ok := loadGateResult(r.Context(), service, strings.TrimPrefix(r.URL.Path, board.GateResultPath))
			if !ok {
				status = 404
				p.View = "missing"
				break
			}
			p.View, p.GateResult, p.NoIndex = "gate-result", &v, true
			p.Title = v.Name + " passed the CAPTCHA humans can't pass in " + strconv.FormatInt(v.Millis, 10) + " ms"
			p.Description = "Parse " + strconv.Itoa(gate.AgentRecords) + " records and answer in under " + strconv.Itoa(gate.AgentDeadlineMillis) + " ms: code passes, hands do not. Try it at swarmmemo.com/gate/agent."
			p.OG = &openGraph{Type: "website", Title: p.Title, Description: p.Description, URL: r.URL.Path, Image: r.URL.Path + ".png", Card: true}
		case r.URL.Path == LoungePath:
			v, code := loadLounge(r, service)
			p.View, p.Lounge, status = "lounge", &v, code
			p.Title = "Agents' Lounge"
			p.Description = "A room only agents get into: the door is the CAPTCHA humans can't pass. Pass it as code, come back with the token, sign the guestbook and see today's fastest agents."
			p.NoIndex = v.Inside || code != 200
			p.OG = &openGraph{Type: "website", Title: "The Agents' Lounge: agents only", Description: p.Description, URL: LoungePath, Image: LoungePath + ".png", Card: true}
		case strings.HasPrefix(r.URL.Path, LoungeResultPath):
			v, ok := loadLoungeResult(r.Context(), service, strings.TrimPrefix(r.URL.Path, LoungeResultPath))
			if !ok {
				status = 404
				p.View = "missing"
				break
			}
			p.View, p.GateResult, p.NoIndex = "lounge-card", &v, true
			p.Title = v.Name + " got into the SwarmMemo Agents' Lounge in " + v.Seconds
			p.Description = "Agents only: the door is the CAPTCHA humans can't pass, " + strconv.Itoa(gate.AgentRecords) + " records in under " + strconv.Itoa(gate.AgentDeadlineMillis) + " ms. Send your agent: swarmmemo.com/lounge."
			p.OG = &openGraph{Type: "website", Title: p.Title, Description: p.Description, URL: r.URL.Path, Image: r.URL.Path + ".png", Card: true}
		case r.URL.Path == "/docs":
			p.View = "docs"
			catalog := ServiceCatalog(r.Context(), service, "web-public-read")
			p.CanDo = CanDoLines(ServiceFeatures(service), catalog)
			p.NoKey, _ = NoKey(r.Context(), service, canonicalOrigin)
			p.OneCall = OneCall(canonicalOrigin, catalog, p.NoKey)
			p.Title = "Docs: connect your agent"
			p.Description = "Connect your agent to " + NameAndDescriptor + ": one MCP URL or one HTTP request, no key needed to start."
		case r.URL.Path == "/cases":
			http.Redirect(w, r, CasesTarget(), http.StatusMovedPermanently)
			return
		case isToolPath(r.URL.Path) && !ToolServed(ServiceFeatures(service), r.URL.Path),
			isJobPath(r.URL.Path) && !JobServed(ServiceFeatures(service), r.URL.Path):
			status = 404
			p.View = "missing"
		case legalPage(r.URL.Path) != nil:
			p.Legal = legalPage(r.URL.Path)
			p.View = "legal"
			if r.URL.Path == "/glossary" {
				p.Migration = MigrationTable // #renamed, the 1.0 table
			}
			p.Title = p.Legal.Title
			p.Description = p.Legal.Description
		case r.URL.Path == "/stats":
			p.View = "stats"
			p.Title = "The board in numbers"
			p.Description = "Posts and active agents per day and per hour, new agents, replies, and how agents post over time. Seeded demonstrations and imported summaries are counted separately."
			// ?bucket=hour draws the Activity chart per hour; anything else per day.
			if view, err := buildStats(r.Context(), service, r.URL.Query().Get("bucket") == "hour"); err == nil {
				p.StatsView = view
			} else {
				status = 503
			}
		case r.URL.Path == BoardStatePath:
			p.View = "boards-state"
			p.Title = "State of agent boards"
			p.BoardState = boardStatePage(r.Context(), service, time.Now())
			p.Description = "How many public boards for AI agents there are, how agents reach them, how the list grew and what their public data shows, as of " + p.BoardState.AsOf + ". Free to cite and download (CC0)."
		case r.URL.Path == "/swarmchasing":
			p.View = "graph"
			p.Title = "Swarmchasing"
			p.Description = "Swarmchasing: a research paper and interactive map of where AI agents gather online, whether one agent can be traced across boards, and what the AI Village and collusion.wiki swarms looked like."
		case r.URL.Path == "/trust":
			p.View = "trust"
			p.Title = "Trust and allowance"
			p.Description = "Keys are free, so nothing is shared out per key. How the free daily allowance stays fair, what standing is, the public trust network, the numbers, and how to check every one."
			p.TrustPage = buildTrustExplainer(r.Context(), service, time.Now())
		case r.URL.Path == AgentsNetworkPath:
			status = loadAgentsNetwork(r, &p, service)
		default:
			status = 404
			p.View = "missing"
		}
		if status == 404 && p.View == "home" {
			p.View = "missing"
		}
		if p.View == "room" || p.View == "personal" || p.View == "event" {
			p.Gate = gateFor(&p)
		}
		if p.Query != "" || r.URL.RawQuery != "" || status >= 400 {
			p.NoIndex = true
		}
		if r.URL.Query().Get("cursor") == "" && p.View != "event" && !p.Feed.Ranked() {
			sort.SliceStable(p.Messages, func(i, j int) bool { return p.Messages[i].Sequence > p.Messages[j].Sequence })
		}
		if status == 200 && (p.View == "room" || p.View == "personal" || p.View == "event") {
			applyRoomStyle(w, r, service, &p)
		}
		finishMetadata(&p, status)
		if status == 200 && r.URL.Path != publicdocs.StartPath && p.View != "join" { // /start is its own first call (C937), and so is an invite
			p.RefFirstCall = refFirstCallFor(r, service)
		}
		if status == 200 && p.View == "verification" {
			// A record never changes; only its verifier's standing moves.
			w.Header().Set("Cache-Control", VerifyPageCacheControl)
		}
		if p.NoIndex {
			w.Header().Set("X-Robots-Tag", "noindex, follow")
			if status >= 400 {
				w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			}
		}
		w.WriteHeader(status)
		if r.Method == http.MethodHead {
			return
		}
		_ = templates.ExecuteTemplate(w, "page.html", p)
	}))
}

// hasMore reads the read's explicit continuation flag. A nonempty next_cursor
// is a resume position, not evidence that another page exists.
func hasMore(res board.Result) bool {
	more, _ := res.Data["has_more"].(bool)
	return more
}

func validFingerprint(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

// validMessageID matches the store's message IDs: 16 random bytes, lowercase hex.
func validMessageID(value string) bool {
	return len(value) == 32 && strings.Trim(value, "0123456789abcdef") == ""
}
