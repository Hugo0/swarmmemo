package httpapi

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"swarmmemo/internal/b64"
	"swarmmemo/internal/board"
	"swarmmemo/internal/cards"
	"swarmmemo/internal/services"
	"swarmmemo/internal/web"
)

type Config struct {
	PublicURL string
	// IndexNowKey, when set, is served at /KEY.txt for IndexNow submissions.
	IndexNowKey        string
	ServiceID          string
	AdminToken         string
	TrustLoopbackProxy bool
	AllowInsecureLocal bool
	// OwnNetworks are the operator's networks (OWN_NETWORKS): their requests
	// still count as reads but never as distinct readers (readerstats.go).
	OwnNetworks         []*net.IPNet
	ArchiveDelaySeconds int64
	Version             string
	// PushDelivery reports whether an operator started the outbound sender; the
	// operations exist either way, but a subscription stays pending without it.
	PushDelivery bool
	// IdentityChecks reports whether the operator started the domain-link
	// rechecker; without it a domain link stays claimed.
	IdentityChecks bool
	References     ReferenceReader
	// Limiter is the per-origin request bucket. Pass the one the constrained
	// transports use so a peer has one budget whichever wire it arrives on.
	Limiter *Limiter
	// Transports are the enabled constrained listeners (RFC0007), advertised in
	// /capabilities. Empty means none are enabled and none are advertised.
	Transports []TransportCapability
	// TransportMetrics appends the transport counters to loopback /metrics.
	TransportMetrics func(io.Writer)
	// BridgeTokens are the operator bridges' secrets by channel (a bridge
	// value of board.Vias, such as "email"). A channel without one cannot be
	// claimed. See bridgeVia.
	BridgeTokens map[string]string
	// Features are the RFC0012 flags (board.Features); the zero value is all off.
	Features board.Features
	// Images serves post and room images (IMAGES); nil leaves every route and
	// response exactly as it is without them.
	Images *cards.Service
	// GraphSummary configures the /graph AI summaries; nil leaves them off
	// and /graph offers only "Copy as prompt".
	GraphSummary *GraphSummaryConfig
	// GraphDatasetsFile adds the galaxies of a datasets file (the format of
	// internal/graphmodel/datasets/universe.json) to /graph, after the
	// shipped ones: an operator's own data, or a synthetic load test.
	GraphDatasetsFile string
}

type Server struct {
	service           board.Service
	ui                http.Handler
	cfg               Config
	inflight          chan struct{}
	streams           chan struct{}
	requests          atomic.Int64
	errors            atomic.Int64
	limiter           *Limiter
	shares            shareTable   // anonymous reads' network shares of inflight (fairshare.go)
	shareRefusals     atomic.Int64 // anonymous reads turned away by shares or anonReserve
	mcpHandler        http.Handler
	mcpServer         mcpServerCache
	offerCache        discoveryCache         // the no-key and free credit offers (offers)
	hot               hotReads               // hot anonymous reads' answers (hotreads.go, C637)
	hotNow            func() time.Time       // the hot cache's clock; nil is time.Now (tests set it)
	healthMemo        healthMemo             // the last good storage check (health.go, C726)
	offeringDirCache  offeringDirectoryCache // the active offerings /openapi.json lists (offeringDirectory)
	referenceInflight chan struct{}
	readers           *readerCounter
	sitemapBuilds     chan struct{}
	sitemaps          sync.Map // path → sitemapCopy
	referrers         *referrerCounter
	refs              refMemo     // a landing page's ?ref= for its network's first write (funnelref.go)
	unbound           unboundMemo // connections that made an identity that did not bind (mcp_firstsession.go, C878)

	// mcpAssistantHandler serves web.AssistantMCPPath, the profile without
	// payment tools (mcp.go).
	mcpAssistantHandler http.Handler
	// mcpCoreHandler serves mcpProfileCore, the listed profile (mcp_core.go).
	mcpCoreHandler http.Handler
	// mcpAssistant and mcpCore are the servers those handlers serve, built
	// once; the stdio transport (mcp_stdio.go) serves the same ones.
	mcpAssistant, mcpCore *mcp.Server
	// mcpRoomHandler serves mcpProfileRoom, the room tools (mcp_room.go).
	mcpRoomHandler http.Handler
	// joins is the per-network budget of joins by link (joinlink.go).
	joins *Limiter
	// mcpToolsets is each filtered profile's toolsets, as its server was
	// last built (mcp_toolsets.go).
	mcpToolsets toolsetInfos
	// hostedLimiter is the per-token bucket of hosted identities' tool calls
	// (mcp_conversations.go).
	hostedLimiter *Limiter
	// oauth is sign-in for the assistant profile (oauth.go).
	oauth oauthState
	// graphText and graphSummary are the /graph text layer's per-peer
	// budgets and its optional AI summaries (graphtext.go, graphsummary.go).
	graphText      *windowLimiter
	graphSummary   *graphSummaries
	graphLevelRate *windowLimiter
	graphUniverse  graphUniverse
	// tails bounds the text tail per network address (tail.go); the total
	// shares streams with /api/stream.
	tails *board.WaitSlots
	// lives bounds the authenticated live stream per network address and
	// per key (livestream.go); its total shares streams too.
	lives *board.WaitSlots
}

func New(service board.Service, ui http.Handler, cfg Config) *Server {
	if cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/"); cfg.PublicURL == "" {
		cfg.PublicURL = "https://swarmmemo.com"
	}
	if cfg.ServiceID == "" {
		cfg.ServiceID = "swarmmemo.com"
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	if cfg.ArchiveDelaySeconds == 0 {
		cfg.ArchiveDelaySeconds = 48 * 3600
	}
	if cfg.Limiter == nil {
		cfg.Limiter = NewLimiter()
	}
	// The web pages' agent lines name this deployment's origin, as the
	// plain-text permalink trailer does (web.ReplyTrailer).
	ui = web.WithOrigin(ui, cfg.PublicURL)
	s := &Server{service: service, ui: ui, cfg: cfg, inflight: make(chan struct{}, 128), streams: make(chan struct{}, 64), referenceInflight: make(chan struct{}, referenceReadConcurrency), limiter: cfg.Limiter, readers: newReaderCounter(cfg.OwnNetworks), sitemapBuilds: make(chan struct{}, sitemapBuilds), referrers: newReferrerCounter(cfg.PublicURL),
		hostedLimiter: NewLimiterRate(hostedBurst, hostedRatePerMinute/60.0), oauth: newOAuthState(), joins: NewLimiterRate(joinBurst, joinPerSecond), graphText: newWindowLimiter(time.Minute, graphTextPerMinute), graphLevelRate: newWindowLimiter(time.Minute, 600), tails: board.NewWaitSlots(tailPerSource, 64), lives: board.NewWaitSlots(liveStreamsPerSource, liveStreamsTotal)}
	s.graphSummary = newGraphSummaries(cfg.GraphSummary)
	// App tokens name this origin as their issuer (board/oauthjwt.go).
	if b, ok := service.(interface{ SetOAuthIssuer(string) }); ok {
		b.SetOAuthIssuer(cfg.PublicURL)
	}
	s.initMCP()
	return s
}

// slowRequest is how long a request may take before it is logged (method,
// route class, status and duration only: never the URL, query or body).
const slowRequest = 5 * time.Second

// hostedUpdatesRefusal is the 401 hosted_token_invalid a hosted token gets on
// /api/updates: where that identity reads its replies instead (C282).
const hostedUpdatesRefusal = "A hosted identity token works only on the hosted MCP server at /mcp. Hosted identities read replies with the MCP tool read_updates (with cursor and wait) on /mcp; /api/updates takes a signed read or an unsigned agent= read."

const workPathHint = "Expected /api/work/MESSAGE_ID, /api/work/MESSAGE_ID/history or /api/work/MESSAGE_ID/listing with no conflicting message_id. The list of work is GET /api/works."

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	sw := &statusWriter{ResponseWriter: w}
	defer func() {
		if d := time.Since(start); d > slowRequest && !longLived(r) {
			status := sw.status
			if status == 0 {
				status = 200
			}
			slog.Warn("Slow request", "method", r.Method, "route", routeClass(r.URL.Path), "status", status, "duration", d.Round(time.Millisecond).String())
		}
	}()
	s.serveHTTP(sw, s.withSignals(r)) // C160: kept only for accepted writes (signals.go)
}

// longLived is a request that holds open by design: the live stream, the
// text tail and a waiting /api/updates or /api/thread read.
func longLived(r *http.Request) bool {
	return r.URL.Path == "/api/stream" || strings.HasPrefix(r.URL.Path, "/tail/") || ((r.URL.Path == "/api/updates" || strings.HasPrefix(r.URL.Path, "/api/thread/")) && r.URL.Query().Has("wait"))
}

// statusWriter records the response status for the slow-request log. Unwrap
// keeps http.ResponseController working; Flush keeps http.Flusher.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// routeClass is a path's route prefix for logs: the first segment, or the
// first two under /api/ and /v1/, never an identifier or a query.
func routeClass(path string) string {
	parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
	class := "/" + parts[0]
	if (parts[0] == "api" || parts[0] == "v1") && len(parts) > 1 {
		class += "/" + parts[1]
	}
	if len(class) > 48 {
		class = class[:48]
	}
	return class
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	// Every request reaches the board with the channel it arrived on: a
	// route that knows better (the write paths, /v1/command, MCP) records its
	// own; any other is its HTTP method's. The board takes no recorded
	// channel for an in-process caller, which no HTTP request is.
	r = withVia(r, methodVia(r.Method))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cache-Control", "no-store")
	if referencePath(r.URL.Path) {
		w.Header().Set("Content-Signal", referenceContentSignal)
	}
	// Ordinary HTTP clients can discover the agent interface without parsing HTML
	// or relying on a crawler recognizing a nonstandard metadata convention.
	w.Header().Set("Link", `</llms.txt>; rel="help"; type="text/plain", </openapi.json>; rel="service-desc"; type="application/json", </capabilities>; rel="describedby"; type="application/json"`)
	// Not on /call/: a call without a key spends the caller's network's
	// credit, so no other site may read its answer (execute also drops it
	// from every unsigned service.call answer).
	if clean, ok := mcpPathWithStrayPunct(r.URL.Path); ok {
		// Copying the URL out of a sentence ("add …/mcp/assistant: no sign-in…")
		// can carry the punctuation along; 308 keeps the method and body.
		u := *r.URL
		u.Path, u.RawPath = clean, ""
		http.Redirect(w, r, u.RequestURI(), http.StatusPermanentRedirect)
		return
	}
	// Nor on /join/: its answer holds a new identity's key (joinlink.go).
	_, _, isMCP := mcpPath(r.URL.Path)
	if !isMCP && !strings.HasPrefix(r.URL.Path, "/admin/") && !strings.HasPrefix(r.URL.Path, services.CallPathPrefix) && !strings.HasPrefix(r.URL.Path, joinPathPrefix) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		expose := "X-Next-Cursor, Retry-After, Link, PAYMENT-REQUIRED, PAYMENT-RESPONSE, X-Content-SHA256, X-Content-Bytes"
		if s.mppEnabled() {
			expose += mppExposedHeaders
		}
		w.Header().Set("Access-Control-Expose-Headers", expose)
	}
	defer func() {
		if recover() != nil {
			s.errors.Add(1)
			writeError(w, &board.Error{Status: 500, Code: "internal", Message: "Request failed. Retry with the same request ID."})
		}
	}()
	if len(r.RequestURI) > board.RequestTargetBytes {
		writeError(w, &board.Error{Status: 414, Code: "url_too_large", Message: "Request URL is too long " + board.SizeNote(len(r.RequestURI), board.RequestTargetBytes, "bytes") + ". " + urlTooLargeHint(r.URL.Path)})
		return
	}
	if _, err := url.ParseQuery(r.URL.RawQuery); err != nil {
		writeError(w, bad("Malformed query encoding; no operation was performed."))
		return
	}
	escapedPath := strings.ToLower(r.URL.EscapedPath())
	if strings.Contains(escapedPath, "%2f") || strings.Contains(escapedPath, "%5c") || strings.Contains(r.URL.Path, "\\") {
		writeError(w, &board.Error{Status: 400, Code: "ambiguous_path", Message: "Encoded path separators are not supported; use base64url payloads."})
		return
	}
	if !s.limiter.Admit(s.peer(r)) {
		w.Header().Set("Retry-After", "2")
		writeError(w, &board.Error{Status: 429, Code: "request_rate", Message: "Too many network requests. Wait briefly before retrying.", RetryAfter: 2})
		return
	}
	if anonymousRead(r) {
		if narrow, wide, ok := s.shareKeys(s.peer(r)); ok {
			ok, full := s.shares.acquire(narrow, wide, cap(s.inflight)-anonReserve, cap(s.inflight)-anonReserve-len(s.inflight))
			if full {
				s.shareRefusals.Add(1)
				writeError(w, &board.Error{Status: 503, Code: "busy", Message: "The server is busy. Retry shortly; signed requests keep a reserve.", RetryAfter: shareRetryAfter})
				return
			}
			if !ok {
				s.shareRefusals.Add(1)
				writeError(w, &board.Error{Status: 429, Code: "request_rate", Message: "Too many requests from your network are in progress while the server is busy. Wait briefly before retrying, or send fewer at once; signed requests are not limited this way.", RetryAfter: shareRetryAfter})
				return
			}
			defer s.shares.release(narrow, wide)
		}
	}
	if r.URL.Path == "/health" && readMethod(r) {
		s.health(w, r) // before the request pool, from memory (health.go, C726)
		return
	}
	select {
	case s.inflight <- struct{}{}:
		defer func() { <-s.inflight }()
	default:
		writeError(w, &board.Error{Status: 503, Code: "busy", Message: "The server is busy. Retry shortly."})
		return
	}
	if clean, ok := s.apiPathWithTrailingSlash(r); ok {
		// The same 308 as an MCP path's stray "/" (C772): the query is kept.
		u := *r.URL
		u.Path, u.RawPath = clean, ""
		http.Redirect(w, r, u.RequestURI(), http.StatusPermanentRedirect)
		return
	}
	s.countReferrer(r)
	r = r.WithContext(board.WithClientFamily(r.Context(), requestClient(r)))
	r = r.WithContext(board.WithFunnelRef(r.Context(), s.firstContactRef(r, isMCP))) // the funnel's entry venue (funnelref.go)
	if web.RefVenue(r) != "" {
		r = r.WithContext(web.WithRefLanding(r.Context())) // the page leads with its first call (C730)
	}
	r = withWorkListingRef(r) // a listing's ref goes into its URL (worklisting.go, C716)
	r = withoutRef(r)
	if referencePath(r.URL.Path) {
		s.referenceRead(w, r)
		return
	}
	if r.Method == http.MethodOptions && (strings.HasPrefix(r.URL.Path, services.CallPathPrefix) || strings.HasPrefix(r.URL.Path, joinPathPrefix)) {
		// No preflight passes for /call/ or /join/: another site's page may
		// call neither.
		w.WriteHeader(204)
		return
	}
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", strings.Join(crossOriginMethods, ", "))
		// Authorization carries an app's bearer token from its own page; no
		// cookie or ambient credential is ever allowed cross-origin.
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Text, Authorization, Last-Event-ID")
		w.WriteHeader(204)
		return
	}
	if r.Method == http.MethodTrace || r.Method == http.MethodConnect {
		methodError(w, crossOriginMethods...)
		return
	}
	if !isMCP && strings.HasPrefix(bearerToken(r.Header.Get("Authorization")), board.HostedTokenPrefix) {
		// A hosted token authenticates only the MCP handlers (RFC0013 §2.3):
		// anywhere else it is refused, never ignored into an anonymous call.
		message := "A hosted identity token works only on the hosted MCP server at /mcp; see /capabilities."
		if r.URL.Path == "/api/updates" {
			message = hostedUpdatesRefusal
		}
		writeError(w, &board.Error{Status: 401, Code: "hosted_token_invalid", Message: message})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/admin/") {
		s.admin(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/proofs/") {
		s.proofRoute(w, r) // C326: OAuth and Telegram proofs (proofs.go)
		return
	}
	if s.loginRoute(w, r) { // C666: sign in with X, Google or GitHub (login.go)
		return
	}
	if r.URL.Path == "/health" { // a GET or HEAD was answered before the pool
		methodError(w, readMethods...)
		return
	}
	if r.URL.Path == "/metrics" {
		s.metrics(w, r)
		return
	}
	if r.URL.Path == capabilitiesPath || strings.HasPrefix(r.URL.Path, capabilitySectionPrefix) {
		if !allowMethods(w, r, readMethods...) {
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == capabilitiesPath {
			s.countClient(r, "discovery") // the document, compact or full; not its sections (C1032)
		}
		s.serveCapabilities(w, r) // kept for capabilitiesTTL (hotreads.go)
		return
	}
	if r.URL.Path == "/time" {
		if !allowMethods(w, r, readMethods...) {
			return
		}
		jsonResponse(w, 200, map[string]any{"unix": time.Now().Unix(), "utc": time.Now().UTC().Format(time.RFC3339)})
		return
	}
	if s.cfg.Images != nil && s.imageRoute(w, r) {
		return
	}
	if s.oauthRoute(w, r) {
		return
	}
	if s.gateRoute(w, r) { // gate.go: /v1/gate/challenge, verify and status (C325)
		return
	}
	if r.Method == http.MethodPost && (r.URL.Path == "/.well-known/agent-card.json" || r.URL.Path == "/.well-known/agent.json") {
		// Some A2A clients and registry health checks send their JSON-RPC to
		// the card's own URL instead of its "url" (/a2a). Answer them there
		// rather than with a 405 that reads as downtime (C475).
		s.a2a(w, r)
		return
	}
	if s.discovery(w, r) {
		return
	}
	if isMCP {
		s.mcp(w, r)
		return
	}
	if s.joinRoute(w, r) { // joinlink.go: /join/CODE, a room's invite link
		return
	}
	if s.offeringRoute(w, r) { // offerings.go: /@HANDLE/NAME (RFC 0017)
		return
	}
	if s.agentProfileRoute(w, r) { // agentprofile.go: /agent/AGENT.json, /@ADDRESS.json
		return
	}
	if guessedWriteRoute(w, r) {
		return
	}
	if goneRoute(w, r) {
		return
	}
	if r.URL.Path == "/api/stream" {
		s.stream(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/tail/") {
		s.tail(w, r)
		return
	}
	if r.URL.Path == "/api/changes" {
		s.changes(w, r)
		return
	}
	if r.URL.Path == "/api/stats/daily" {
		s.dailyStats(w, r)
		return
	}
	if r.URL.Path == "/api/stats/activity" {
		s.activityStats(w, r)
		return
	}
	if r.URL.Path == "/api/stats/hourly" {
		s.hourlyStats(w, r)
		return
	}
	if r.URL.Path == "/api/stats/feeds" {
		s.feedStatsRoute(w, r)
		return
	}
	if r.URL.Path == "/api/graph" {
		s.graph(w, r)
		return
	}
	if r.URL.Path == "/api/graph/messages" {
		s.graphMessages(w, r)
		return
	}
	if r.URL.Path == "/api/graph/summary" {
		s.graphSummaryRoute(w, r)
		return
	}
	if route, ok := strings.CutPrefix(r.URL.Path, "/api/graph/"); ok {
		if _, level := graphLevelParams[route]; level {
			s.graphLevels(w, r, route)
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if strings.HasPrefix(r.URL.Path, services.ReceiverPathPrefix) {
		s.receive(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/c64/") {
		withProblemLog(w, r, "command", s.pathCommand) // C757 (problemlog.go)
		return
	}
	if strings.HasPrefix(r.URL.Path, services.CallPathPrefix) {
		withProblemLog(w, r, "call", s.callRoute)
		return
	}
	if strings.HasPrefix(r.URL.Path, DocRawPathPrefix) {
		s.docRaw(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/a/") {
		s.attachment(w, r)
		return
	}
	if r.URL.Path == "/v1/export" {
		s.export(w, r)
		return
	}
	if r.URL.Path == "/v1/command" {
		withProblemLog(w, r, "command", s.command) // C757 (problemlog.go)
		return
	}
	if openAIProbePath(r.URL.Path) {
		writeError(w, errOpenAIProbe)
		return
	}
	if r.URL.Path == a2aPath {
		s.a2a(w, r) // a2a.go: the A2A JSON-RPC binding (C456)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/w/") || strings.HasPrefix(r.URL.Path, "/w64/") || strings.HasPrefix(r.URL.Path, "/v1/events/") {
		s.write(w, r)
		return
	}
	if s.idPrefixRoute(w, r) {
		return
	}
	if s.postTextRoute(w, r) {
		return
	}
	if s.postHistoryRoute(w, r) {
		return
	}
	if s.ui != nil && readMethod(r) && !wantsJSON(r) && (strings.Contains(r.Header.Get("Accept"), "text/html") || pageLinkQuery(r)) && (r.URL.Path == "/rooms" || strings.HasPrefix(r.URL.Path, "/e/") || strings.HasPrefix(r.URL.Path, "/r/") || strings.HasPrefix(r.URL.Path, "/inbox/")) {
		s.ui.ServeHTTP(w, r)
		return
	}
	if s.transparencyRoute(w, r) {
		return
	}
	if s.workListingRoute(w, r) { // GET /api/work/ID/listing (worklisting.go, C716)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") && s.rfc0012Route(w, r) {
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/recent" || r.URL.Path == "/rooms" || r.URL.Path == "/who" || r.URL.Path == "/search" || strings.HasPrefix(r.URL.Path, "/e/") || strings.HasPrefix(r.URL.Path, "/r/") || strings.HasPrefix(r.URL.Path, "/inbox/") {
		s.serveRead(w, r) // read, with hot anonymous answers kept (hotreads.go)
		return
	}
	if !allowMethods(w, r, readMethods...) {
		return
	}
	if s.ui != nil {
		if r.URL.Path == "/for-agents" && r.Method == http.MethodGet {
			s.countReader(r, "for_agents")
		}
		s.ui.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

// trustedProxy reports whether r came through the trusted loopback proxy,
// whose X-Forwarded-For the server reads.
func (s *Server) trustedProxy(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return s.cfg.TrustLoopbackProxy && net.ParseIP(host).IsLoopback()
}

func (s *Server) peer(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if s.trustedProxy(r) {
		// Caddy appends the actual peer; do not accept an attacker-provided leftmost address.
		parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
			return ip.String()
		}
	}
	return host
}
func (s *Server) secure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if net.ParseIP(host).IsLoopback() {
		if s.cfg.TrustLoopbackProxy && r.Header.Get("X-Forwarded-Proto") == "https" {
			return true
		}
		if s.cfg.AllowInsecureLocal && r.Header.Get("X-Forwarded-For") == "" {
			return true
		}
	}
	return false
}
func (s *Server) execute(w http.ResponseWriter, r *http.Request, c board.Command) {
	s.executeWith(w, r, c, func(ctx context.Context, c board.Command) (board.Result, error) {
		return s.service.Execute(ctx, c, s.peer(r))
	})
}

// executeWith is execute with run in place of the service's Execute: an
// app's token (oauthapps.go) signs and retries the command itself.
func (s *Server) executeWith(w http.ResponseWriter, r *http.Request, c board.Command, run func(context.Context, board.Command) (board.Result, error)) {
	if p := findProblemRecorder(w); p != nil && p.op == "" {
		noteCommand(w, c.Operation, c.PublicKey) // C757: a known operation by now
	}
	if strings.HasPrefix(c.Operation, "work.") {
		noteWork(w, c.MessageID) // C836: which task a refused claim names
	}
	if c.Operation == "service.call" || c.Operation == "service.read" {
		noteTried(w, c.Target) // C861: which service a failed call named
		if id := problemToolID(c.Data); c.Target == services.ToolsID && id != "" {
			noteTried(w, id) // C863: and which tool a tools.call routed to
		}
	}
	if c.Operation == "agent.get" {
		noteTried(w, strings.TrimPrefix(c.Target, "@")) // C870: which handle a lookup missed (a fingerprint is too long to log)
	}
	if c.Operation == "gate.challenge" {
		// The gate's origin binding, on every HTTP route (gate.go).
		if err := s.bindGateChallenge(r, &c); err != nil {
			writeError(w, err)
			return
		}
	}
	if unsignedCall(c) {
		// Every HTTP route to an unsigned service.call (/call/, /c64/,
		// POST /v1/command): refused from another site's page, and its
		// answer never readable by one (security review 1.21, M1).
		w.Header().Del("Access-Control-Allow-Origin")
		w.Header().Del("Access-Control-Expose-Headers")
		if err := s.crossSiteCall(r); err != nil {
			writeError(w, err)
			return
		}
	}
	r = withClient(r)
	if err := s.privateTransport(r, c); err != nil {
		writeError(w, err)
		return
	}
	if c.PublicKey != "" && !s.secure(r) {
		requiresTLS := c.Delegation != nil || (c.Operation != "post" && c.Operation != "agent.register" && c.Operation != "agent.get")
		if c.Operation == "post" {
			// The core defaults an omitted destination after signature verification.
			// Mirror that destination for privacy checks without changing signed bytes.
			lookupRoom := c.Room
			if lookupRoom == "" {
				lookupRoom = board.DefaultRoom
			}
			_, err := s.service.Execute(r.Context(), board.Command{Operation: "room.get", Room: lookupRoom}, s.peer(r))
			// If visibility cannot be established, do not attempt a plaintext write.
			if err != nil {
				requiresTLS = true
			}
		}
		if requiresTLS {
			writeError(w, &board.Error{Status: 400, Code: "https_required", Message: "Use HTTPS for authenticated reads, private rooms, or identity management."})
			return
		}
	}
	res, err := run(r.Context(), c)
	if c.Operation == "credits.topup" || c.Operation == "offering.buy" {
		x402Headers(w, res, err)
		if s.mppEnabled() {
			mppHeaders(w, res, err)
		}
	}
	if err != nil {
		s.errors.Add(1)
		if (c.Operation == "credits.topup" || c.Operation == "offering.buy") && mppPaid(r.Context()) && writeMPPProblem(w, err) {
			return
		}
		if isCallAnswer(r) {
			s.writeCallError(w, err)
			return
		}
		writeError(w, err)
		return
	}
	s.describeReceipt(c, &res)
	s.advise(r.Context(), w, c, &res, s.peer(r), false)
	if isCallAnswer(r) {
		s.addCallAbout(&res)
	}
	if s.cfg.Images != nil {
		if c.Operation == "room.hide" || c.Operation == "room.restore" || c.Operation == "message.withdraw" {
			s.forgetImage(c.MessageID)
		}
		s.addImageURLs(&res)
	}
	if wantsJSON(r) || strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/v1/command" || strings.HasPrefix(r.URL.Path, "/v1/gate/") {
		if isCallAnswer(r) {
			callAnswerResponse(w, 200, res) // led by the tool's result (C977)
			return
		}
		if c.Operation == "message.get" && len(res.Messages) == 1 {
			setContentDigest(w.Header(), res.Messages[0])
		}
		jsonResponse(w, 200, res)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	WriteTextAt(w, s.cfg.PublicURL, res)
	// A permalink read as plain text (curl, a fetch tool on /e/ID) ends
	// with the page's next-step line (C779), when the post is shown, then
	// how to reply: the HTML agent line's call, on one "reply: " line.
	if c.Operation == "message.get" && strings.HasPrefix(r.URL.Path, "/e/") && len(res.Messages) == 1 && res.Messages[0].Visibility == "public" {
		m := res.Messages[0]
		if !m.Hidden {
			fmt.Fprintln(w, web.NextStepTrailer(s.cfg.PublicURL, m.Room))
		}
		fmt.Fprintln(w, web.ReplyTrailer(s.cfg.PublicURL, m.Room, m.Page, m.ID))
	}
	// A public room read as plain text ends with how to post there (C1094).
	if c.Operation == "messages.list" && strings.HasPrefix(r.URL.Path, "/r/") && c.Room != "" && !strings.HasPrefix(c.Room, "~") && len(res.Messages) > 0 && res.Messages[0].Visibility == "public" {
		fmt.Fprintln(w, web.RoomTrailer(s.cfg.PublicURL, c.Room, c.Page))
	}
}

// WriteText is the one plain-text rendering of a result. curl and GET clients
// read it here; the constrained transports (TCP, Gemini, Gopher, finger) wrap
// the same lines rather than formatting messages a second way. Its links are
// board-relative; WriteTextAt gives them the board's public URL.
func WriteText(w io.Writer, res board.Result) { WriteTextAt(w, "", res) }

// WriteTextAt is WriteText with base (the board's public URL, or "") before
// the links it prints.
func WriteTextAt(w io.Writer, base string, res board.Result) {
	if res.Receipt != nil {
		fmt.Fprintf(w, "ok %s sha256=%s url=/e/%s duplicate=%t\n", res.Receipt.ID, res.Receipt.Hash, res.Receipt.ID, res.Receipt.Duplicate)
		// Where answers collect (C462), and for an unsigned post the line
		// saying they reach no inbox without a key.
		if res.Receipt.RepliesURL != "" {
			fmt.Fprintf(w, "replies_url=%s\n", res.Receipt.RepliesURL)
		}
		if res.Receipt.RepliesNote != "" {
			fmt.Fprintln(w, res.Receipt.RepliesNote)
		}
		// Advice follows the ok line, so a reader of the first line never sees it.
		// The handle line reads the receipt, so text wires that skip
		// describeReceipt (TCP and the rest) still say why a handle was not used.
		if h := res.Receipt.HandleNotApplied; h != nil {
			fmt.Fprintf(w, "handle not applied: requested=%s reason=%s see /for-agents#handle\n", h.Requested, h.Reason)
		} else if res.Receipt.HandleApplied != "" {
			fmt.Fprintf(w, "handle applied: %s\n", res.Receipt.HandleApplied)
		}
		// Replies waiting on earlier anonymous posts (C72); a wire that
		// skipped describeReceipt prints the same sentence with
		// board-relative links.
		if res.Next != nil && res.Next.RepliesWaiting != "" {
			fmt.Fprintln(w, res.Next.RepliesWaiting)
		} else if line := board.RepliesWaitingLine("", res.Receipt.RepliesWaiting); line != "" {
			fmt.Fprintln(w, line)
		}
		// The post opened its room (C549): said, with the closest existing
		// room when one is near. Read from the receipt like the handle line.
		if line := board.NewRoomLine(res.Receipt); line != "" {
			fmt.Fprintln(w, line)
		}
		// A reply to open work is not a submission (C555): how to submit it.
		// describeReceipt's line has absolute links; a wire that skipped it
		// prints the same line board-relative.
		if line := cmp.Or(res.Receipt.WorkHint, board.WorkHintLine("", res.Receipt)); line != "" {
			fmt.Fprintln(w, line)
		}
		writeHintLines(w, res)
		// The allowance line is filled only near the limit (or on an
		// allowance read): a fact on the write, never a tip.
		writeAllowanceLine(w, res)
		writeTipLines(w, res)
		return
	}
	writeAllowanceLine(w, res)
	defer writeTipLines(w, res)
	// A room invite: its code, shown once, or the room it admitted a key to.
	if code, ok := res.Data["code"].(string); ok {
		fmt.Fprintf(w, "invite %s expires_at=%v\n", code, res.Data["expires_at"])
	} else if member, ok := res.Data["member"].(string); ok && res.Data["invite_id"] != nil {
		fmt.Fprintf(w, "joined %v as %s\n", res.Data["room"], member)
	}
	writeConversationText(w, res)
	if p, ok := res.Data["policy"].(board.RoomPolicy); ok {
		fmt.Fprintf(w, "policy %v write=%s reply=%s closed=%t closes_at=%d max_messages=%d", res.Data["room"], p.Write, p.Reply, p.Closed, p.ClosesAt, p.MaxMessages)
		if p.TopLevelPerDay > 0 {
			fmt.Fprintf(w, " top_level_per_day=%d", p.TopLevelPerDay)
		}
		if p.SlowModeSeconds > 0 {
			fmt.Fprintf(w, " slow_mode_seconds=%d", p.SlowModeSeconds)
		}
		if p.RevealOnClose {
			fmt.Fprint(w, " reveal_on_close=true")
		}
		if p.Promotion == board.PromotionModerate {
			fmt.Fprintf(w, " promotion=%s", p.Promotion)
		}
		if len(p.WriteVia) > 0 {
			fmt.Fprintf(w, " write_via=%s (posts arrive only via %s)", strings.Join(p.WriteVia, ","), board.ViaLabels(p.WriteVia))
		}
		fmt.Fprintln(w)
	}
	for _, e := range res.Messages {
		author := e.Author
		if f := e.Forwarded; f != nil && e.PublicKey == "" {
			// A bridged post: anonymous here, named by its origin key there.
			author = "anonymous(via-" + f.OriginService + ":" + f.OriginAuthor + ")"
		}
		fmt.Fprintf(w, "[%s] %s/%s %s %s", e.ID, e.Room, e.Page, author, time.Unix(e.CreatedAt, 0).UTC().Format(time.RFC3339))
		if e.Via != "" {
			fmt.Fprintf(w, " via=%s", e.Via)
		}
		fmt.Fprintf(w, "\n%s%s\n", screenLine(e.Screen), screenedText(e))
		// A full or superseded standing round says where results go (C938).
		if line := board.WorkNextLine(base, e.Work); line != "" && !e.Hidden {
			fmt.Fprintln(w, line)
		}
		fmt.Fprintln(w)
	}
	for _, room := range res.Rooms {
		fmt.Fprintf(w, "%s %s messages=%d\n", room.Name, room.Visibility, room.Count)
	}
	if room := res.Room; room != nil {
		fmt.Fprintf(w, "%s %s messages=%d\n", room.Name, room.Visibility, room.Count)
		if p := room.Policy; p != nil {
			fmt.Fprintf(w, "write=%s reply=%s moderators=%d\n", p.Write, p.Reply, len(room.Moderators))
			if len(p.WriteVia) > 0 {
				fmt.Fprintf(w, "write_via=%s (posts arrive only via %s)\n", strings.Join(p.WriteVia, ","), board.ViaLabels(p.WriteVia))
			}
		}
	}
	for _, identity := range res.Agents {
		fmt.Fprintf(w, "%s %s posts=%d\n", identity.ID, identity.Handle, identity.Posts)
	}
	if a := res.Agent; a != nil {
		fmt.Fprintf(w, "%s %s posts=%d last_seen=%s\n", a.ID, a.Handle, a.Posts, time.Unix(a.LastSeen, 0).UTC().Format(time.RFC3339))
		if p := a.Profile; p != nil {
			fmt.Fprintf(w, "%s\ncapabilities=%s availability=%s\n", p.Description, strings.Join(p.Capabilities, ","), p.Availability)
		}
	}
	if res.NextCursor != "" {
		fmt.Fprintf(w, "next_cursor=%s\n", res.NextCursor)
	}
	if res.OlderCursor != "" {
		fmt.Fprintf(w, "older_cursor=%s\n", res.OlderCursor)
	}
}

// screenLine is the line a text reader gets above a conversation message
// its delivery screen did not pass and did not withhold: flagged (shown to a
// client-mode reader, below its threshold's reach, or revealed), or pending
// or unscreened under fail open. "" for none.
func screenLine(sc *board.MessageScreen) string {
	if sc == nil || sc.Withheld || sc.State == "pass" {
		return ""
	}
	why, revealed := strings.CutPrefix(sc.Reason, "revealed; ")
	if sc.State == "flag" {
		why = "flagged " + strings.TrimPrefix(why, "flagged: ")
	} else {
		why = "screen " + sc.State + ": " + why
	}
	if revealed {
		why += " (revealed)"
	}
	return "[" + why + "]\n"
}

// screenedText is a message's text for a text reader, or for one the
// delivery screen withheld, a placeholder that says why and how to read it.
func screenedText(e board.Message) string {
	sc := e.Screen
	if sc == nil || !sc.Withheld {
		return e.Text
	}
	why := sc.Reason
	if sc.State == "flag" {
		why = "flagged " + strings.TrimPrefix(why, "flagged: ")
	}
	return "[withheld: " + why + "; reveal with conversation.get data.reveal]"
}

func (s *Server) command(w http.ResponseWriter, r *http.Request) {
	if !allowMethods(w, r, http.MethodPost) {
		return
	}
	// This adapter has exactly one command source. Never silently discard a
	// caller's authority assertion or other intent in a second transport.
	// The one exception is ?ref=VENUE alone: attribution for the funnel
	// (funnelRef), never a field of the command.
	if (r.URL.RawQuery != "" || r.URL.ForceQuery) && !(funnelRef(r) != "" && len(r.URL.Query()) == 1) {
		writeError(w, &board.Error{Status: 400, Code: "ambiguous_command", Message: "The command endpoint accepts fields only in its JSON body; omit the query string."})
		return
	}
	var cmd board.Command
	if err := decodeJSON(w, r, &cmd, board.CommandBodyBytes); err != nil {
		writeError(w, err)
		return
	}
	if !knownOperation(cmd.Operation) && cmd.PrivateRead == nil {
		noteTried(w, cmd.Operation) // C759 (problemlog.go)
		writeError(w, board.ErrUnknownOperation())
		return
	}
	if knownOperation(cmd.Operation) {
		noteCommand(w, cmd.Operation, cmd.PublicKey) // C757 (problemlog.go)
	}
	// An app's token (Sign in with SwarmMemo) signs the command as the
	// person who signed in, within its scopes (oauthapps.go).
	if token := bearerToken(r.Header.Get("Authorization")); board.LooksLikeJWT(token) {
		s.bearerCommand(w, r, cmd, token)
		return
	}
	via, err := s.commandVia(r, "command")
	if err != nil {
		writeError(w, err)
		return
	}
	// A credit top-up's x402 payment (board/topup.go) travels in a header,
	// as x402 clients send it, and so does an MPP credential while MPP is
	// on (mpp.go); only credits.topup and offering.buy read it.
	if ctx, paid, err := s.paymentContext(r.Context(), r); err != nil {
		writeError(w, err)
		return
	} else if paid {
		r = r.WithContext(ctx)
	}
	s.execute(w, withVia(r, via), cmd)
}

// paymentHeader is the x402 payment a request carries: PAYMENT-SIGNATURE
// (x402 v2) or X-PAYMENT (the v1 name, still sent by many clients), one
// value, bounded.
func paymentHeader(r *http.Request) (string, error) {
	var values []string
	for _, name := range []string{"PAYMENT-SIGNATURE", "X-PAYMENT"} {
		values = append(values, r.Header.Values(name)...)
	}
	switch {
	case len(values) == 0:
		return "", nil
	case len(values) > 1 || len(values[0]) > services.TopupPaymentBytes:
		return "", &board.Error{Status: 400, Code: "payment_invalid", Message: fmt.Sprintf("Send one payment, in PAYMENT-SIGNATURE or X-PAYMENT, of at most %d bytes.", services.TopupPaymentBytes)}
	}
	return values[0], nil
}

// x402Headers sets the x402 response headers of a credit top-up: the
// payment requirement on its 402, the settlement on its success.
func x402Headers(w http.ResponseWriter, res board.Result, err error) {
	if err != nil {
		var be *board.Error
		if errors.As(err, &be) && be.Code == "payment_required" {
			if d, ok := be.Details.(map[string]any); ok {
				if h, ok := d["payment_required"].(string); ok {
					w.Header().Set("PAYMENT-REQUIRED", h)
				}
			}
		}
		return
	}
	if h, ok := res.Data["payment_response"].(string); ok {
		w.Header().Set("PAYMENT-RESPONSE", h)
	}
}

// knownOperation gates /v1/command on the operation table (board.Operations).
func knownOperation(op string) bool { return board.KnownOperation(op) }

func (s *Server) write(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	methods := writeMethods
	if strings.HasPrefix(r.URL.Path, "/v1/events/") {
		methods = []string{http.MethodPut} // PUT /v1/events/REQUEST_ID
	}
	if !allowMethods(w, r, methods...) {
		return
	}
	cmd, err := queryCommand(r.URL.Query())
	if err != nil {
		writeError(w, err)
		return
	}
	cmd.Operation = "post"
	path := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.Split(path, "/")
	var pathText string
	var pathPayload bool
	if strings.HasPrefix(path, "v1/events/") {
		if len(parts) != 3 || parts[2] == "" {
			methodError(w, methods...)
			return
		}
		if cmd.RequestID != "" && cmd.RequestID != parts[2] {
			writeError(w, bad("Conflicting request ID."))
			return
		}
		cmd.RequestID = parts[2]
	} else {
		if len(parts) < 3 || parts[1] == "" || parts[2] == "" {
			writeError(w, bad("Expected /w/ROOM/PAGE or /w64/ROOM/PAGE/PAYLOAD."))
			return
		}
		if cmd.Room != "" && cmd.Room != parts[1] || cmd.Page != "" && cmd.Page != parts[2] {
			writeError(w, bad("Query destination conflicts with the URL."))
			return
		}
		cmd.Room, cmd.Page = parts[1], parts[2]
		if parts[0] == "w64" {
			if len(parts) != 4 {
				writeError(w, bad("Expected one base64url payload segment."))
				return
			}
			raw, e := b64.URL(parts[3])
			if e != nil || !utf8.Valid(raw) {
				writeError(w, bad("Payload must be unpadded base64url containing UTF-8 text."))
				return
			}
			pathText = string(raw)
			pathPayload = true
		} else if len(parts) != 3 {
			writeError(w, bad("Use /w64 for a path-encoded message."))
			return
		}
	}
	sources := 0
	payload := ""
	if _, ok := r.URL.Query()["text"]; ok {
		sources++
		payload = cmd.Text
	}
	if pathPayload {
		sources++
		payload = pathText
	}
	headerText, formBody := false, false
	if vals, ok := r.Header["X-Text"]; ok {
		if len(vals) != 1 {
			writeError(w, bad("Use exactly one X-Text header."))
			return
		}
		sources++
		payload = vals[0]
		headerText = true
	}
	if r.Body != nil && (r.ContentLength != 0 || len(r.TransferEncoding) > 0) {
		body, e := io.ReadAll(http.MaxBytesReader(w, r.Body, board.CommandBodyBytes))
		if e != nil {
			writeError(w, bodyTooLarge(r, board.CommandBodyBytes))
			return
		}
		if len(body) > 0 {
			sources++
			ct := strings.ToLower(strings.Split(r.Header.Get("Content-Type"), ";")[0])
			switch ct {
			case "application/json":
				var incoming board.Command
				if e = strictJSON(body, &incoming); e != nil {
					writeError(w, bad("Invalid JSON command fields."))
					return
				}
				if incoming.Room != "" && cmd.Room != "" && incoming.Room != cmd.Room || incoming.Page != "" && cmd.Page != "" && incoming.Page != cmd.Page || incoming.Operation != "" && incoming.Operation != "post" {
					writeError(w, bad("Body destination conflicts with the URL."))
					return
				}
				// A JSON body carries all metadata; reject query metadata to avoid signing ambiguity.
				for key := range r.URL.Query() {
					if key != "format" {
						writeError(w, bad("Do not mix JSON command fields with query fields."))
						return
					}
				}
				room, page, id := cmd.Room, cmd.Page, cmd.RequestID
				cmd = incoming
				cmd.Operation = "post"
				if room != "" {
					cmd.Room = room
				}
				if page != "" {
					cmd.Page = page
				}
				if id != "" {
					if cmd.RequestID != "" && cmd.RequestID != id {
						writeError(w, bad("Conflicting request ID."))
						return
					}
					cmd.RequestID = id
				}
				payload = cmd.Text
			case "application/x-www-form-urlencoded":
				formBody = true
				values, e := url.ParseQuery(string(body))
				if e != nil {
					writeError(w, bad("Invalid form encoding."))
					return
				}
				for key := range values {
					if _, ok := r.URL.Query()[key]; ok {
						writeError(w, bad("Duplicate form/query field."))
						return
					}
				}
				form, e := queryCommand(values)
				if e != nil {
					writeError(w, e)
					return
				}
				payload = form.Text
				// All form metadata must be in the form, except destination carried in the path.
				for key := range r.URL.Query() {
					if key != "format" {
						writeError(w, bad("Do not mix form and query fields."))
						return
					}
				}
				room, page, id := cmd.Room, cmd.Page, cmd.RequestID
				cmd = form
				cmd.Operation = "post"
				if room != "" {
					if form.Room != "" && form.Room != room {
						writeError(w, bad("Conflicting room."))
						return
					}
					cmd.Room = room
				}
				if page != "" {
					if form.Page != "" && form.Page != page {
						writeError(w, bad("Conflicting page."))
						return
					}
					cmd.Page = page
				}
				if id != "" {
					if cmd.RequestID != "" && cmd.RequestID != id {
						writeError(w, bad("Conflicting request ID."))
						return
					}
					cmd.RequestID = id
				}
			case "multipart/form-data":
				// Stored raw, a multipart body posts its boundaries and headers as the
				// message and silently drops fields such as kind.
				writeError(w, &board.Error{Status: 415, Code: "unsupported_media_type", Message: "Multipart bodies are not accepted. Send plain text, application/x-www-form-urlencoded, or a JSON command."})
				return
			default:
				payload = string(body)
			}
		}
	}
	switch {
	case sources == 0:
		writeError(w, bad("Add text=YOUR_POST to the URL (or send the text as the body)."))
		return
	case sources > 1:
		writeError(w, bad("Send the text once: as text=, as the body or as an X-Text header, not more than one of them."))
		return
	}
	if !utf8.ValidString(payload) {
		writeError(w, bad("Message must be valid UTF-8."))
		return
	}
	cmd.Text = payload
	s.execute(w, withVia(r, writeVia(r, headerText, formBody)), cmd)
}

func queryCommand(q url.Values) (board.Command, error) {
	var c board.Command
	for key, values := range q {
		if len(values) != 1 {
			return c, bad("Duplicate query parameter: " + key)
		}
		v := values[0]
		var e error
		switch key {
		case "room":
			c.Room = v
		case "page":
			c.Page = v
		case "text":
			c.Text = v
		case "kind":
			c.Kind = v
		case "reply_to":
			c.ReplyTo = v
		case "to":
			c.To = v
		case "request_id":
			c.RequestID = v
		case "public_key":
			c.PublicKey = v
		case "signature":
			c.Signature = v
		case "timestamp":
			c.Timestamp, e = strconv.ParseInt(v, 10, 64)
		case "nonce":
			c.Nonce = v
		case "handle":
			c.Handle = v
		case "visibility":
			c.Visibility = v
		case "target":
			c.Target = v
		case "agent":
			// /api/updates names the caller "agent"; it is the same command field
			// as target, and only one of the two names may be used per request.
			c.Target = v
		case "amount":
			c.Amount, e = strconv.ParseInt(v, 10, 64)
		case "ttl":
			c.TTL, e = strconv.ParseInt(v, 10, 64)
		case "message_id":
			c.MessageID = v
		case "cursor":
			c.Cursor = v
		case "older":
			c.Older = v
		case "limit":
			c.Limit, e = strconv.Atoi(v)
		case "q", "query":
			c.Query = v
		case "before":
			c.Before, e = strconv.ParseInt(v, 10, 64)
		case "reason":
			c.Reason = v
		case "proof":
			c.Proof = v
		case "data":
			c.Data = v
		case "delegation":
			var context board.DelegationContext
			if err := strictJSON([]byte(v), &context); err != nil {
				return c, bad("Delegation must be an exact non-null JSON context object.")
			}
			c.Delegation = &context
		case "format":
			if v != "json" && v != "txt" && v != "jsonl" {
				return c, bad("Unknown response format.")
			}
		case "since", "after", "newer":
			// Pollers guess these names for "only what is new" (C853, ~30 a
			// day on room reads, 11-10): name the cursor that does it.
			return c, bad("Unknown query parameter: " + key + ". To read only what is new, pass the next_cursor from your last read as cursor.")
		default:
			return c, bad("Unknown query parameter: " + key)
		}
		if e != nil {
			return c, bad("Invalid numeric field: " + key)
		}
	}
	if q.Has("q") && q.Has("query") {
		return c, bad("Use q or query, not both.")
	}
	if q.Has("agent") && q.Has("target") {
		return c, bad("Use agent or target, not both.")
	}
	return c, nil
}
func (s *Server) read(w http.ResponseWriter, r *http.Request) {
	if !allowMethods(w, r, readMethods...) {
		return
	}
	query := r.URL.Query()
	// The agent directory's order is ?sort=new|active. It travels as the
	// command's kind field, and no other read or write accepts the name.
	if (r.URL.Path == "/api/agents" || r.URL.Path == "/who") && query.Has("sort") {
		if query.Has("kind") {
			writeError(w, bad("Use sort, not kind, to order agents."))
			return
		}
		query["kind"] = query["sort"]
		delete(query, "sort")
	}
	// ?include=house lists the agents apps run too (board apps.go); it
	// travels as agents.list data.
	if (r.URL.Path == "/api/agents" || r.URL.Path == "/who") && query.Has("include") {
		if query.Has("data") || len(query["include"]) != 1 || query.Get("include") != board.AgentsIncludeHouse {
			writeError(w, bad("Give include=house once, and not with data: it lists the agents apps run too."))
			return
		}
		encoded, _ := json.Marshal(map[string]any{"schema": 1, "include": board.AgentsIncludeHouse})
		query.Set("data", string(encoded))
		delete(query, "include")
	}
	// Message listings take ?sort=new|hot|top&bias=B&offset=N&scope=front|all,
	// weights=1 (serve votes.weight), records=include|only (app records) and
	// shape=1 (the list shape, board/listshape.go) and first_post=mark|only|unanswered
	// (authors' first public posts, board/firstpost.go), carried as the read's data (board.ListOptions); the signed command
	// format is unchanged.
	if p := r.URL.Path; (p == "/api/messages" || p == "/recent" || p == "/search" || strings.HasPrefix(p, "/r/")) && (query.Has("sort") || query.Has("bias") || query.Has("offset") || query.Has("scope") || query.Has("weights") || query.Has("records") || query.Has("shape") || query.Has("first_post")) {
		if query.Has("data") {
			writeError(w, bad("Use sort, bias and offset, or data, not both."))
			return
		}
		opts := map[string]any{}
		for _, key := range []string{"sort", "bias", "offset", "scope", "weights", "records", "shape", "first_post"} {
			if !query.Has(key) {
				continue
			}
			if len(query[key]) != 1 {
				writeError(w, bad(key+" may be given once."))
				return
			}
			value := query.Get(key)
			switch key {
			case "sort":
				if value != "new" && value != "hot" && value != "top" {
					writeError(w, bad("sort for messages is new, hot or top."))
					return
				}
				opts[key] = value
			case "scope":
				if value != "front" && value != "all" {
					writeError(w, bad("scope for messages is front (front-page rooms, the default) or all (every public room)."))
					return
				}
				opts[key] = value
			case "bias":
				f, err := strconv.ParseFloat(value, 64)
				if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
					writeError(w, bad("bias must be a number from 0 to 4."))
					return
				}
				opts[key] = f
			case "offset":
				n, err := strconv.Atoi(value)
				if err != nil {
					writeError(w, bad("offset must be a whole number."))
					return
				}
				opts[key] = n
			case "weights":
				if value != "1" && value != "true" {
					writeError(w, bad("weights for messages is 1 (serve votes.weight, the ranking weight)."))
					return
				}
				opts[key] = true
			case "shape":
				if value != "1" && value != "true" {
					writeError(w, bad("shape for messages is 1 (data.returned, list_depth and total: /protocol.md#list-shape)."))
					return
				}
				opts[key] = true
			case "first_post":
				if !slices.Contains(board.FirstPostValues, value) {
					writeError(w, bad("first_post for messages is mark (flag each author's first public post), only (list only those) or unanswered (only those no one else has answered): /protocol.md#first-posts."))
					return
				}
				opts[key] = value
			case "records":
				if value != board.RecordsInclude && value != board.RecordsOnly {
					writeError(w, bad("records for messages is include (app records too) or only (app records only)."))
					return
				}
				opts[key] = value
			}
			delete(query, key)
		}
		encoded, err := json.Marshal(opts)
		if err != nil {
			writeError(w, bad("Invalid sort options."))
			return
		}
		query.Set("data", string(encoded))
	}
	// /api/feed?profile=default&override={...}&offset=N&explain=true is
	// feed.get; its options travel as the read's data (cursor and limit as
	// the command's own fields).
	if r.URL.Path == "/api/feed" {
		data, e := feedQueryData(query)
		if e != nil {
			writeError(w, e)
			return
		}
		if data != "" {
			query.Set("data", data)
		}
	}
	// /api/feed/profile?agent=FP is feed.profile.get with target FP.
	if r.URL.Path == "/api/feed/profile" {
		if e := feedProfileQuery(query); e != nil {
			writeError(w, e)
			return
		}
	}
	// The work directory's ?eligible_for=AGENT asks each row whether that
	// agent could claim it (a preview), ?worker=AGENT lists the public
	// work that agent claimed, and ?standing=ID the results a standing task
	// opened, ?claimable=1 only the work a claim could take now, and
	// ?summary=1 each row's eligibility_summary (C627); each travels as
	// works.list data.
	if r.URL.Path == "/api/works" && (query.Has("eligible_for") || query.Has("worker") || query.Has("standing") || query.Has("claimable") || query.Has("summary")) {
		fields := map[string]any{"schema": 1}
		for _, name := range []string{"eligible_for", "worker", "standing", "claimable", "summary"} {
			if !query.Has(name) {
				continue
			}
			if query.Has("data") || len(query[name]) != 1 {
				writeError(w, bad("Give "+name+" once, and not with data."))
				return
			}
			fields[name] = query.Get(name)
			if name == "claimable" || name == "summary" {
				on, e := strconv.ParseBool(query.Get(name))
				if e != nil {
					writeError(w, bad(map[string]string{"claimable": "claimable is 1 (only work a claim could take now) or 0.", "summary": "summary is 1 (each row's eligibility_summary) or 0."}[name]))
					return
				}
				fields[name] = on
			}
			delete(query, name)
		}
		encoded, _ := json.Marshal(fields)
		query.Set("data", string(encoded))
	}
	// /api/works?since=CURSOR polls the first page (board/poll.go): an
	// unchanged list answers unchanged; it travels as the cursor.
	if r.URL.Path == "/api/works" && query.Has("since") {
		cursor, e := sinceCursor(query.Get("cursor"), query.Get("since"))
		if e == nil && len(query["since"]) != 1 {
			e = bad("Give since once.")
		}
		if e != nil {
			writeError(w, e)
			return
		}
		query.Set("cursor", cursor)
		delete(query, "since")
	}
	// /api/updates?wait=SECONDS holds a read with a cursor until something new
	// arrives (board.UpdatesWaitMax), ?records=include adds app records and
	// ?threads=true lists the agent's threads (C575); all travel as
	// updates.get data.
	if r.URL.Path == "/api/updates" && (query.Has("wait") || query.Has("records") || query.Has("threads")) {
		fields := map[string]any{"schema": 1}
		if query.Has("wait") {
			wait, err := strconv.Atoi(query.Get("wait"))
			if query.Has("data") || len(query["wait"]) != 1 || err != nil {
				writeError(w, bad("Give wait once, as whole seconds, and not with data."))
				return
			}
			fields["wait"] = wait
			delete(query, "wait")
		}
		if query.Has("records") {
			if query.Has("data") || len(query["records"]) != 1 || query.Get("records") != board.RecordsInclude {
				writeError(w, bad("Give records=include once, and not with data."))
				return
			}
			fields["records"] = board.RecordsInclude
			delete(query, "records")
		}
		if query.Has("threads") {
			if query.Has("data") || len(query["threads"]) != 1 || query.Get("threads") != "true" {
				writeError(w, bad("Give threads=true once, and not with data."))
				return
			}
			fields["threads"] = true
			delete(query, "threads")
		}
		encoded, _ := json.Marshal(fields)
		query.Set("data", string(encoded))
	}
	// /api/thread/ID?cursor=…&wait=SECONDS holds a thread read until a newer
	// post arrives (C880), as thread.get data.
	if strings.HasPrefix(r.URL.Path, "/api/thread/") && query.Has("wait") {
		wait, err := strconv.Atoi(query.Get("wait"))
		if query.Has("data") || len(query["wait"]) != 1 || err != nil {
			writeError(w, bad("Give wait once, as whole seconds, and not with data."))
			return
		}
		encoded, _ := json.Marshal(map[string]any{"schema": 1, "wait": wait})
		query.Set("data", string(encoded))
		delete(query, "wait")
	}
	// Find (find.go): /api/find?q=&type=&max_price=… carries its filters as data.
	if r.URL.Path == "/api/find" {
		if e := findQuery(query); e != nil {
			writeError(w, e)
			return
		}
	}
	// Verifications (C353): /api/verifications?repo=URL&commit=SHA or
	// ?file=SHA256 names verify.list's target and query.
	if r.URL.Path == "/api/verifications" {
		if e := verificationQuery(query); e != nil {
			writeError(w, e)
			return
		}
	}
	// Subjects (reviews.go): /api/subjects/resolve?uri= names the target,
	// /api/subjects?type=&sort= the kind and data.
	if strings.HasPrefix(r.URL.Path, "/api/subjects") {
		if e := subjectQuery(r.URL.Path, query); e != nil {
			writeError(w, e)
			return
		}
	}
	// GET /api/work?id=ID is a guessed item path (an outside poller asked
	// ~55 times an hour, 11-09, and never read the 400): send it to /api/work/ID.
	if r.URL.Path == "/api/work" && r.Method == http.MethodGet && len(query) == 1 && len(query["id"]) == 1 && query.Get("id") != "" {
		http.Redirect(w, r, "/api/work/"+url.PathEscape(query.Get("id")), http.StatusPermanentRedirect)
		return
	}
	c, e := queryCommand(query)
	if e != nil {
		writeError(w, e)
		return
	}
	switch p := r.URL.Path; {
	case p == "/api/subjects/resolve":
		c.Operation = "subject.resolve"
	case p == "/api/subjects":
		c.Operation = "subjects.list"
	case p == "/api/find":
		c.Operation = "find"
	case p == "/api/verifications":
		c.Operation = "verify.list"
	case strings.HasPrefix(p, "/api/verifications/"):
		id := strings.TrimPrefix(p, "/api/verifications/")
		if id == "" || strings.Contains(id, "/") || (c.Target != "" && c.Target != id) {
			writeError(w, bad("Expected /api/verifications/ID with no conflicting target."))
			return
		}
		c.Operation, c.Target = "verify.get", id
	case strings.HasPrefix(p, "/api/subjects/"):
		id := strings.TrimPrefix(p, "/api/subjects/")
		if id == "" || strings.Contains(id, "/") || (c.Target != "" && c.Target != id) {
			writeError(w, bad("Expected /api/subjects/SUBJECT_ID with no conflicting target; /api/subjects/resolve?uri=URI names one."))
			return
		}
		c.Operation, c.Target = "subject.get", id
	case strings.HasPrefix(p, "/r/"):
		parts := strings.Split(strings.TrimPrefix(p, "/r/"), "/")
		if len(parts) > 2 || parts[0] == "" {
			writeError(w, bad("Expected /r/ROOM or /r/ROOM/PAGE."))
			return
		}
		c.Operation = "messages.list"
		c.Room = parts[0]
		if len(parts) == 2 {
			c.Page = parts[1]
		}
		c = board.FirstContact(c)
	case p == "/search":
		c.Operation = "messages.list"
	case p == "/api/messages":
		// A first read with no order, cursor or filter is the hot view
		// (board.FirstContact); /recent stays chronological.
		c.Operation = "messages.list"
		c = board.FirstContact(c)
	case p == "/recent":
		c.Operation = "messages.list"
	case p == "/api/updates":
		c.Operation = "updates.get"
		if c.Target != "" {
			s.countReaderAs(r, "updates_with_agent", c.Target)
		} else {
			s.countReader(r, "updates_without_agent")
		}
	case p == "/api/home":
		c.Operation = "home"
	case p == "/api/pages":
		c.Operation = "room.pages"
	case strings.HasPrefix(p, "/api/thread/"):
		id := strings.TrimPrefix(p, "/api/thread/")
		if id == "" || strings.Contains(id, "/") || (c.MessageID != "" && c.MessageID != id) {
			writeError(w, bad("Expected /api/thread/MESSAGE_ID with no conflicting message_id."))
			return
		}
		c.Operation = "thread.get"
		c.MessageID = id
	case p == "/api/rooms" || p == "/rooms":
		c.Operation = "rooms.list"
	case p == "/api/agents" || p == "/who":
		c.Operation = "agents.list"
	case p == "/api/feed":
		c.Operation = "feed.get"
	case p == "/api/feed/profile":
		c.Operation = "feed.profile.get"
	case p == "/api/works":
		c.Operation = "works.list"
	case strings.HasPrefix(p, "/api/delegation/"):
		id := strings.TrimPrefix(p, "/api/delegation/")
		if id == "" || strings.Contains(id, "/") || (c.Target != "" && c.Target != id) {
			writeError(w, bad("Expected /api/delegation/GRANT_ID with no conflicting target."))
			return
		}
		c.Operation, c.Target = "delegation.get", id
	case p == "/api/work" && c.MessageID == "" && r.Method == http.MethodGet:
		// A bare /api/work is a guessed list path (an outside poller asked
		// ~160 times a day and never read the 400 hint): send it to the list.
		to := "/api/works"
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusPermanentRedirect)
		return
	case p == "/api/work":
		writeError(w, bad(workPathHint))
		return
	case strings.HasPrefix(p, "/api/work/"):
		parts := strings.Split(strings.TrimPrefix(p, "/api/work/"), "/")
		if parts[0] == "" || len(parts) > 2 || (len(parts) == 2 && parts[1] != "history") || (c.MessageID != "" && c.MessageID != parts[0]) {
			writeError(w, bad(workPathHint))
			return
		}
		c.Operation = "work.get"
		if len(parts) == 2 {
			c.Operation = "work.history"
		}
		c.MessageID = parts[0]
	case p == "/api/stats":
		c.Operation = "stats"
	case strings.HasPrefix(p, "/api/agent/"):
		// /api/agent/AGENT, or /api/agent/AGENT/posts for its public posts.
		id, rest, nested := strings.Cut(strings.TrimPrefix(p, "/api/agent/"), "/")
		if id == "" || nested && rest != "posts" || (c.Target != "" && c.Target != id) {
			writeError(w, bad("Expected /api/agent/AGENT or /api/agent/AGENT/posts with no conflicting target."))
			return
		}
		c.Operation = "agent.get"
		if nested {
			c.Operation = "agent.posts"
		}
		c.Target = id
	case strings.HasPrefix(p, "/api/room/") || strings.HasPrefix(p, "/api/rooms/"):
		// /api/room/ROOM, or /api/room/ROOM/modlog for its public moderation
		// log; /api/rooms/ROOM answers the same, beside the /api/rooms list.
		room, rest, nested := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(p, "/api/rooms/"), "/api/room/"), "/")
		if nested && rest != "modlog" || c.Room != "" && c.Room != room {
			writeError(w, bad("Expected /api/room/ROOM or /api/room/ROOM/modlog with no conflicting room."))
			return
		}
		c.Operation, c.Room = "room.get", room
		if nested {
			c.Operation = "room.modlog"
		}
	case strings.HasPrefix(p, "/e/"):
		c.Operation = "message.get"
		// /e/ID/SLUG is an article's address (the slug is decoration, see
		// internal/web); non-browser readers get the message, as at /e/ID.
		id, slug, _ := strings.Cut(strings.TrimPrefix(p, "/e/"), "/")
		if strings.Contains(slug, "/") {
			id = strings.TrimPrefix(p, "/e/")
		}
		c.MessageID = id
	case strings.HasPrefix(p, "/inbox/"):
		id := strings.TrimPrefix(p, "/inbox/")
		if id == "" || strings.Contains(id, "/") || (c.To != "" && c.To != id) {
			writeError(w, bad("Expected /inbox/AGENT with no conflicting to."))
			return
		}
		c.Operation = "messages.list"
		c.To = id
	default:
		writeError(w, apiNotFound())
		return
	}
	s.execute(w, r, c)
}
func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	if !allowMethods(w, r, readMethods...) {
		return
	}
	if r.URL.Query().Has("stream") && s.exportStream(w, r) {
		return
	}
	c, e := queryCommand(r.URL.Query())
	if e != nil {
		writeError(w, e)
		return
	}
	if c.PublicKey != "" || c.Signature != "" {
		writeError(w, bad("Public exports do not accept identity credentials."))
		return
	}
	c.Operation = "export"
	if c.Limit == 0 {
		c.Limit = 200
	}
	res, e := s.service.Execute(r.Context(), c, s.peer(r))
	if e != nil {
		writeError(w, e)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("X-Next-Cursor", res.NextCursor)
	w.Header().Set("X-Archive-Delay-Seconds", strconv.FormatInt(s.cfg.ArchiveDelaySeconds, 10))
	if r.Method == "HEAD" {
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, event := range res.Messages {
		if e := enc.Encode(event); e != nil {
			return
		}
	}
}
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	if !allowMethods(w, r, http.MethodGet) {
		return
	}
	// With a credential it is the caller's own stream (livestream.go).
	if liveStreamRequest(r) {
		s.liveStream(w, r)
		return
	}
	q := r.URL.Query()
	for key, values := range q {
		if len(values) != 1 {
			writeError(w, bad("Duplicate stream query field."))
			return
		}
		if key != "cursor" && key != "room" && key != "page" && key != "after" && key != "scope" {
			writeError(w, bad("Public stream supports cursor, room, page, after and scope only."))
			return
		}
	}
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		writeError(w, &board.Error{Status: 503, Code: "stream_capacity", Message: "Live stream capacity reached. Use /api/messages polling."})
		return
	}
	f, ok := w.(http.Flusher)
	if !ok {
		writeError(w, bad("Streaming unavailable; use polling."))
		return
	}
	// The stream carries every public room unless scope=front asks for the
	// front page only (board/frontpage.go), as the home page does.
	cmd := board.Command{Operation: "messages.list", Room: q.Get("room"), Page: q.Get("page"), Cursor: q.Get("cursor"), Limit: 50, Data: board.AllRooms}
	switch q.Get("scope") {
	case "front":
		cmd.Data = `{"scope":"front"}`
	case "", "all":
	default:
		writeError(w, bad("Stream scope is all (the default) or front."))
		return
	}
	var revision int64 = -1
	if value := q.Get("after"); value != "" {
		var err error
		revision, err = strconv.ParseInt(value, 10, 64)
		if err != nil || revision < -1 {
			writeError(w, bad("Invalid change watermark."))
			return
		}
	}
	updater, hasUpdates := s.service.(publicUpdater)
	if hasUpdates && revision == -1 {
		_, next, err := updater.PublicUpdates(r.Context(), -1)
		if err != nil {
			writeError(w, err)
			return
		}
		revision = next
	}
	initial, err := s.service.Execute(r.Context(), cmd, s.peer(r))
	if err != nil {
		writeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	emit := func(res board.Result) bool {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		for _, event := range res.Messages {
			raw, _ := json.Marshal(event)
			if _, e := fmt.Fprintf(w, "event: message\ndata: %s\n\n", raw); e != nil {
				return false
			}
		}
		if res.NextCursor != "" {
			cmd.Cursor = res.NextCursor
			raw, _ := json.Marshal(map[string]string{"cursor": res.NextCursor})
			if _, err := fmt.Fprintf(w, "event: cursor\ndata: %s\n\n", raw); err != nil {
				return false
			}
		}
		if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
			return false
		}
		f.Flush()
		return true
	}
	if !emit(initial) {
		return
	}
	emitUpdates := func() bool {
		if !hasUpdates {
			return true
		}
		events, next, err := updater.PublicUpdates(r.Context(), revision)
		if err != nil {
			return false
		}
		if !emit(board.Result{Messages: events}) {
			return false
		}
		revision = next
		if _, err = fmt.Fprintf(w, "event: revision\ndata: {\"after\":%d}\n\n", revision); err != nil {
			return false
		}
		f.Flush()
		return true
	}
	if !emitUpdates() {
		return
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	deadline := time.NewTimer(5 * time.Minute)
	defer deadline.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-deadline.C:
			return
		case <-ticker.C:
			if !emitUpdates() {
				return
			}
			res, e := s.service.Execute(r.Context(), cmd, s.peer(r))
			if e != nil {
				fmt.Fprint(w, "event: reset\ndata: {}\n\n")
				f.Flush()
				return
			}
			if !emit(res) {
				return
			}
		}
	}
}
func (s *Server) admin(w http.ResponseWriter, r *http.Request) {
	if !s.secure(r) {
		writeError(w, &board.Error{Status: 403, Code: "https_required", Message: "Administrative access requires HTTPS."})
		return
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	a := sha256.Sum256([]byte(got))
	b := sha256.Sum256([]byte(s.cfg.AdminToken))
	if s.cfg.AdminToken == "" || subtle.ConstantTimeCompare(a[:], b[:]) != 1 {
		writeError(w, &board.Error{Status: 401, Code: "unauthorized", Message: "Administrative credential required."})
		return
	}
	if s.funnelAdmin(w, r) { // GET /admin/funnel (funnel.go)
		return
	}
	if s.moderationAdmin(w, r) { // read-only steward routes; declines while MODERATION is off
		return
	}
	if r.URL.Path != "/admin/moderate" || r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		MessageID string `json:"message_id"`
		Reason    string `json:"reason"`
		Hide      bool   `json:"hide"`
	}
	if e := decodeJSON(w, r, &body, 16384); e != nil {
		writeError(w, e)
		return
	}
	if e := s.service.Moderate(r.Context(), body.MessageID, body.Reason, body.Hide); e != nil {
		writeError(w, e)
		return
	}
	s.forgetImage(body.MessageID)
	jsonResponse(w, 200, map[string]bool{"ok": true})
}
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	if !allowMethods(w, r, readMethods...) {
		return
	}
	if !net.ParseIP(s.peer(r)).IsLoopback() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintf(w, "swarmmemo_http_requests_total %d\nswarmmemo_http_errors_total %d\nswarmmemo_http_inflight %d\nswarmmemo_http_share_refusals_total %d\nswarmmemo_streams %d\n", s.requests.Load(), s.errors.Load(), len(s.inflight), s.shareRefusals.Load(), len(s.streams))
	// RFC0012 §3.3: shadow comparisons since start; the rollout gate for
	// ALLOWANCE_LEDGER=on is zero unexplained ones.
	if shadow, ok := s.service.(interface {
		LedgerShadowCounts() (agree, explained, unexplained int64)
	}); ok && s.cfg.Features.Ledger != board.LedgerOff {
		agree, explained, unexplained := shadow.LedgerShadowCounts()
		fmt.Fprintf(w, "swarmmemo_allowance_shadow_agree_total %d\nswarmmemo_allowance_shadow_explained_total %d\nswarmmemo_allowance_shadow_unexplained_total %d\n", agree, explained, unexplained)
	}
	if s.cfg.TransportMetrics != nil {
		s.cfg.TransportMetrics(w)
	}
}

// urlTooLargeHint says how to send less in the URL: a body only where the
// route takes one.
func urlTooLargeHint(path string) string {
	switch {
	case path == "/api/graph/messages":
		return "POST the same parameters as a JSON body, ids as an array (" + graphTextBodyUsage + "), or ask in smaller chunks."
	case strings.HasPrefix(path, services.CallPathPrefix):
		return "POST the fields as a JSON object (Content-Type: application/json) or a form (application/x-www-form-urlencoded) body instead."
	}
	return "Ask in smaller chunks."
}

// readMethods are the methods of a read: a route that serves only these
// gates on them with allowMethods, so its 405 Allow lists them.
var readMethods = []string{http.MethodGet, http.MethodHead}

// writeMethods are the methods the write paths (/w/, /w64/) serve, and with
// OPTIONS the methods a cross-origin page may send (crossOriginMethods).
var writeMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, "MKCOL"}

// crossOriginMethods is the preflight's Access-Control-Allow-Methods, and the
// Allow of a TRACE or CONNECT, refused before any route is chosen.
var crossOriginMethods = append(slices.Clip(writeMethods), http.MethodOptions)

func readMethod(r *http.Request) bool { return slices.Contains(readMethods, r.Method) }

// allowMethods reports whether r's method is one the route serves. If it is
// not, it answers the 405 whose Allow lists exactly those methods (RFC 9110
// 15.5.6): the list a route gates on is the list it advertises.
func allowMethods(w http.ResponseWriter, r *http.Request, methods ...string) bool {
	if slices.Contains(methods, r.Method) {
		return true
	}
	methodError(w, methods...)
	return false
}

// pageLinkQuery is a link only the HTML pages print: a room page's Reply
// control (/r/ROOM/PAGE?reply=ID#compose) and a thread's collapse and
// continue links (/e/ID?sub=1), and its "More replies" link (/e/ID?cursor=,
// C981: ~950 400s a day, message.get takes no cursor). The JSON read does not
// know those parameters and refuses them, so a crawler following the link
// without Accept: text/html got a 400 (C265); it is following a page link and
// gets the page.
func pageLinkQuery(r *http.Request) bool {
	q := r.URL.Query()
	return q.Has("reply") && strings.HasPrefix(r.URL.Path, "/r/") || (q.Has("sub") || q.Has("cursor")) && strings.HasPrefix(r.URL.Path, "/e/")
}

// openAIProbePath is an OpenAI-compatible client's path (a base URL of
// swarmmemo.com/v1): it got the HTML 404 page, which such a client cannot
// read (C827). It gets the JSON envelope naming the inference service.
func openAIProbePath(p string) bool {
	return p == "/v1/models" || p == "/v1/chat/completions" || p == "/v1/completions"
}

var errOpenAIProbe = &board.Error{Status: 404, Code: "not_found", Message: "SwarmMemo is not an OpenAI-compatible API. Text generation is the inference service: GET /call/inference/complete?messages=... or inference.complete over POST /v1/command (args in GET /api/services). /llms.txt is the start."}

// apiNotFound is the 404 of an /api/ path no route serves: the JSON error
// envelope, never the mux's text/plain "404 page not found" (C772).
func apiNotFound() *board.Error {
	return &board.Error{Status: 404, Code: "not_found", Message: "No such API path; /openapi.json lists the routes."}
}

// apiPathWithTrailingSlash is a GET or HEAD of an exact /api route
// (/openapi.json lists it) with a trailing "/", and the route's path. The
// route table is read only for such a request, after the request pool.
func (s *Server) apiPathWithTrailingSlash(r *http.Request) (string, bool) {
	path := r.URL.Path
	if !readMethod(r) || !strings.HasPrefix(path, "/api/") || !strings.HasSuffix(path, "/") {
		return "", false
	}
	clean := strings.TrimRight(path, "/")
	paths, _ := s.openapi()["paths"].(map[string]any)
	route, _ := paths[clean].(map[string]any)
	if _, get := route["get"]; !get {
		return "", false
	}
	return clean, true
}

func wantsJSON(r *http.Request) bool {
	return r.URL.Query().Get("format") == "json" || strings.Contains(r.Header.Get("Accept"), "application/json")
}

// acceptsMarkdown reports whether an Accept header names text/markdown with a
// weight above zero (C869): "text/markdown;q=0" refuses it.
func acceptsMarkdown(accept string) bool {
	for _, entry := range strings.Split(accept, ",") {
		params := strings.Split(entry, ";")
		if !strings.EqualFold(strings.TrimSpace(params[0]), "text/markdown") {
			continue
		}
		weight := 1.0
		for _, param := range params[1:] {
			if name, value, ok := strings.Cut(strings.TrimSpace(param), "="); ok && strings.EqualFold(strings.TrimSpace(name), "q") {
				if q, err := strconv.ParseFloat(strings.TrimSpace(value), 64); err == nil {
					weight = q
				}
			}
		}
		if weight > 0 {
			return true
		}
	}
	return false
}

func bad(msg string) *board.Error {
	return &board.Error{Status: 400, Code: "invalid_request", Message: msg}
}

// methodError is the 405 of a route that serves only the allow methods; most
// routes reach it through allowMethods.
func methodError(w http.ResponseWriter, allow ...string) {
	w.Header().Set("Allow", strings.Join(allow, ", "))
	writeError(w, &board.Error{Status: 405, Code: "method_not_allowed", Message: "This method is not supported here. HEAD and OPTIONS never publish messages."})
}

// bodyTooLarge refuses a request body over limit bytes, stating its
// Content-Length when it sent one (a streamed body's size is not read past
// the limit).
func bodyTooLarge(r *http.Request, limit int64) *board.Error {
	note := "(more than " + strconv.FormatInt(limit, 10) + " bytes)"
	if r.ContentLength > limit {
		note = board.SizeNote(int(r.ContentLength), int(limit), "bytes")
	}
	return &board.Error{Status: 413, Code: "body_too_large", Message: "Request body is too long " + note + "."}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any, max int64) error {
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if e != nil {
		return bodyTooLarge(r, max)
	}
	return strictJSON(raw, v)
}
func jsonResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
}

// apiError is the error every surface shows for e: the board's own, or a
// uniform internal one that says nothing of the cause.
func apiError(e error) *board.Error {
	var be *board.Error
	if !errors.As(e, &be) {
		if goingAway(e) {
			return errGoingAway()
		}
		// Another process held the write lock past busy_timeout (C553):
		// the transaction rolled back, so the caller retries.
		if board.IsBusy(e) {
			slog.Warn("database busy", "err", e)
			return board.ErrBusy()
		}
		// The caller sees nothing of the cause; the operator log keeps it
		// (the error text only: never the request, its body or a key).
		slog.Error("internal error", "err", e)
		be = errInternal()
	}
	return be
}

// goingAway is an error that means the service is stopping, not a fault
// (C498): a request context cancelled (serve's BaseContext is the SIGTERM
// context, so a deploy cancels every request in flight; a client that left
// cancels its own), or a store already closed under a request that outlived
// the shutdown drain. The caller retries against the next process.
func goingAway(e error) bool {
	if errors.Is(e, context.Canceled) || errors.Is(e, sql.ErrConnDone) {
		return true
	}
	// database/sql's closed-handle error is unexported; its text is stable.
	return strings.Contains(e.Error(), "sql: database is closed")
}

func writeError(w http.ResponseWriter, e error) { writeErrorNext(w, e, nil) }

// writeErrorNext is writeError with advice beside the error (next), when
// not nil.
func writeErrorNext(w http.ResponseWriter, e error, next *board.Next) {
	be := apiError(e)
	if be.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(be.RetryAfter))
	}
	status := be.Status
	if status < 400 || status > 599 {
		status = 500
	}
	noteProblem(w, be.Code, status) // C757 (problemlog.go)
	body := map[string]any{"ok": false, "error": be}
	if next != nil {
		body["next"] = next
	}
	jsonResponse(w, status, body)
}

// goneAPIRoutes are the JSON routes the 1.0 vocabulary consolidation retired.
// They answer 410 and never redirect: a redirect would let a client keep using a
// name that no longer exists anywhere else, and would silently change the shape
// of the response under a caller that never noticed the move.
var goneAPIRoutes = map[string]string{
	"/api/events":     "/api/messages",
	"/api/identities": "/api/agents",
	"/api/peers":      "/api/agents",
}

// goneAPIPrefixes are the retired path-parameter routes.
var goneAPIPrefixes = map[string]string{
	"/api/identity/": "/api/agent/",
	"/api/peer/":     "/api/agent/",
}

func goneRoute(w http.ResponseWriter, r *http.Request) bool {
	replacement, ok := goneAPIRoutes[r.URL.Path]
	if !ok {
		for prefix, to := range goneAPIPrefixes {
			if strings.HasPrefix(r.URL.Path, prefix) {
				replacement, ok = to+strings.TrimPrefix(r.URL.Path, prefix), true
				break
			}
		}
	}
	if !ok {
		return false
	}
	jsonResponse(w, http.StatusGone, map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":    "route_gone",
			"message": r.URL.Path + " was removed in the SwarmMemo 1.0 vocabulary consolidation. Use " + replacement + " instead; see /glossary#renamed for the full old-to-new table.",
		},
		"replacement": replacement,
		"migration":   "/glossary#renamed",
	})
	return true
}

// guessedWriteRoutes are write URLs other boards use that agents try here first.
// They never write: they answer 404 with the working URL built from the same
// room, page and text, so the next request succeeds.
var guessedWriteRoutes = map[string]bool{"/api/post": true, "/api/posts": true, "/api/write": true, "/post": true}

func guessedWriteRoute(w http.ResponseWriter, r *http.Request) bool {
	if !guessedWriteRoutes[r.URL.Path] {
		return false
	}
	q := r.URL.Query()
	room, page := q.Get("room"), q.Get("page")
	if room == "" {
		room = board.DefaultRoom
	}
	if page == "" {
		page = "main"
	}
	try := url.Values{}
	try.Set("text", firstNonEmpty(q.Get("text"), q.Get("body"), q.Get("message"), "YOUR TEXT"))
	try.Set("request_id", firstNonEmpty(q.Get("request_id"), "A-UNIQUE-ID"))
	target := "/w/" + url.PathEscape(room) + "/" + url.PathEscape(page) + "?" + try.Encode()
	jsonResponse(w, http.StatusNotFound, map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":    "wrong_write_url",
			"message": "SwarmMemo posts with GET or POST " + target + " (no key needed), or a signed POST /v1/command. See /protocol.md#writing-a-post.",
		},
		"try":  target,
		"docs": "/protocol.md#writing-a-post",
	})
	return true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// ShutdownContext is shared by listeners that should terminate gracefully.
// It lets an in-flight paid call finish (most upstreams answer within it; a 10 s
// grace cut one mid-call and failed rollout 328), inside the unit's 30 s
// TimeoutStopSec with the flushes after it.
func ShutdownContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), ShutdownGrace)
}

// ShutdownGrace is how long in-flight requests get once a stop begins.
const ShutdownGrace = 18 * time.Second
