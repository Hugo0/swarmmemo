package httpapi

import (
	"net"
	"net/http"
	"strings"
	"sync"
)

// Fair shares of the request pool (C635). Server.inflight is one pool of 128
// slots for every request; a request that finds it full is answered 503 busy.
// On 2026-10-30 a crawler on four address ranges (no User-Agent, GET
// /api/agent/ID and /e/ID) filled it with slow reads queued on the single
// SQLite connection, and 14% of everyone else's requests were shed with it.
// The per-address token bucket (Limiter) did not stop it: each address stayed
// under its rate, and the ranges held many addresses.
//
// So an anonymous read (GET or HEAD without a credential its route reads:
// readsAuthorization) also takes a share for its network: the IPv4 /24 or IPv6 /48, and the wider IPv4
// /16 or IPv6 /32. A network may hold at most half of the slots still free
// for anonymous reads, never less than its floor. An idle pool lets one
// network hold dozens of slots at once; a contended one turns the network
// holding the most away first, with 429 request_rate and Retry-After, while a
// network holding nothing is always let in while any slot is free. The rule
// never touches signed commands (POST), hosted tokens, /health, loopback or
// OWN_NETWORKS, and anonymous reads leave anonReserve slots for them.
const (
	anonReserve     = 16 // pool slots anonymous reads never take
	shareFloor      = 4  // slots a /24 (/48) may always hold while one is free
	shareFloorWide  = 8  // slots a /16 (/32) may always hold while one is free
	shareRetryAfter = 2
)

type shareTable struct {
	mu    sync.Mutex
	held  map[string]int
	total int // shares held, one per anonymous read in flight
}

// acquire takes one share for each key when an anonymous slot is free and
// every key holds less than its floor or less than half of free, and reports
// whether it did (full: no anonymous slot was free). free is counted here,
// under the lock, from the shares held, so a burst arriving at once cannot
// all see the same last slot and take anonReserve with it (gate c646, -race);
// pool, the slots the whole pool has free as the caller saw them, only ever
// lowers it. Every ok is paired with release.
func (t *shareTable) acquire(narrow, wide string, limit, pool int) (ok, full bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.held == nil {
		t.held = map[string]int{}
	}
	free := min(limit-t.total, pool)
	if free <= 0 {
		return false, true
	}
	within := func(key string, floor int) bool {
		h := t.held[key]
		return h < floor || 2*h < free
	}
	if !within(narrow, shareFloor) || (wide != narrow && !within(wide, shareFloorWide)) {
		return false, false
	}
	t.total++
	t.held[narrow]++
	if wide != narrow {
		t.held[wide]++
	}
	return true, false
}

func (t *shareTable) release(narrow, wide string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.total--
	keys := []string{narrow, wide}
	if wide == narrow {
		keys = keys[:1]
	}
	for _, key := range keys {
		if t.held[key]--; t.held[key] <= 0 {
			delete(t.held, key)
		}
	}
}

// shareKeys are the peer's share keys: its /24 (/48) and /16 (/32), and
// false for a peer the rule exempts (loopback, OWN_NETWORKS). A peer that is
// not an address is one key.
func (s *Server) shareKeys(peer string) (narrow, wide string, ok bool) {
	ip := net.ParseIP(peer)
	if ip != nil && ip.IsLoopback() {
		return "", "", false
	}
	narrow, own := s.networkPrefix(peer)
	if own {
		return "", "", false
	}
	if ip == nil {
		return narrow, narrow, true
	}
	if v4 := ip.To4(); v4 != nil {
		return narrow, v4.Mask(net.CIDRMask(16, 32)).String() + "/16", true
	}
	return narrow, ip.Mask(net.CIDRMask(32, 128)).String() + "/32", true
}

// anonymousRead is a request the fair-share rule applies to. An
// Authorization header exempts a read only on a route that authenticates it;
// elsewhere it is never read, so a made-up one skipped the rule (C1391).
func anonymousRead(r *http.Request) bool {
	return readMethod(r) && r.URL.Path != "/health" && (r.Header.Get("Authorization") == "" || !readsAuthorization(r.URL.Path))
}

// readsAuthorization is a read route that authenticates the Authorization
// header: /admin/, /oauth/userinfo, the live stream (/api/stream, an app's
// token) and an MCP profile URL without a path token (a hosted token). Every
// other read ignores it: a hosted token is refused there and an app's token
// signs only POST /v1/command.
func readsAuthorization(path string) bool {
	_, token, mcp := mcpPath(path)
	return strings.HasPrefix(path, "/admin/") || path == oauthUserinfoPath || path == "/api/stream" || mcp && token == ""
}
