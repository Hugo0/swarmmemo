package httpapi

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"swarmmemo/internal/board"
	"swarmmemo/internal/web"
)

// TestCaddyBodyLimitIsCommandBodyBytes holds the proxy's request body cap to
// the app's: Caddy's max_size is board.CommandBodyBytes exactly, so a body
// the app would accept is never refused at the edge (2MB was 2,000,000 bytes,
// 97,152 short of the app's 2 MiB) and the app's own 413 is the one agents see.
func TestCaddyBodyLimitIsCommandBodyBytes(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/caddy/Caddyfile")
	if os.IsNotExist(err) {
		t.Skip("deploy/ is not in this tree (public snapshot)")
	}
	if err != nil {
		t.Fatal(err)
	}
	sizes := regexp.MustCompile(`(?m)^\s*max_size\s+(\S+)\s*$`).FindAllStringSubmatch(string(raw), -1)
	if len(sizes) == 0 {
		t.Fatal("deploy/caddy/Caddyfile has no request_body max_size")
	}
	for _, m := range sizes {
		if got := caddyBytes(t, m[1]); got != board.CommandBodyBytes {
			t.Errorf("Caddyfile max_size %s is %d bytes; board.CommandBodyBytes is %d", m[1], got, board.CommandBodyBytes)
		}
	}
	if n := strings.Count(string(raw), "openai-apps-challenge"); n != 1 {
		t.Errorf("Caddyfile names the OpenAI challenge path %d times; it is served once, by Caddy", n)
	}
}

// TestCaddyLogKeepsNoSecretPath runs the access log's own URI rule over every
// path that carries a secret or a message's text, however it is written: the
// log keeps none of it. The rule names the sections whose second segment is
// public; a path of any other section is cut after the first.
func TestCaddyLogKeepsNoSecretPath(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/caddy/Caddyfile")
	if os.IsNotExist(err) {
		t.Skip("deploy/ is not in this tree (public snapshot)")
	}
	if err != nil {
		t.Fatal(err)
	}
	rules := regexp.MustCompile(`(?m)^\s*request>uri regexp "([^"]+)" "([^"]+)"\s*$`).FindAllStringSubmatch(string(raw), -1)
	if logs := strings.Count(string(raw), "output file "); len(rules) == 0 || len(rules) != logs {
		t.Fatalf("%d request>uri rules for %d access logs", len(rules), logs)
	}
	for _, rule := range rules {
		cut := regexp.MustCompile(rule[1])
		for path, want := range map[string]string{
			joinPathPrefix + "~room.SECRET":             "/join",
			joinPathPrefix + "~room.SECRET?format=json": "/join",
			"/JOIN/SECRET":                     "/JOIN",
			"/%6Aoin/SECRET":                   "/",
			"/j%6Fin/SECRET":                   "/j",
			"/join%2FSECRET":                   "/join",
			"//join/SECRET":                    "/",
			"http://swarmmemo.com/join/SECRET": "/join",
			"https://swarmmemo.com/mcp/t/SECRET?text=SECRET": "/mcp/t",
			"HTTPS://swarmmemo.com/mcp/t/SECRET":             "",
			"/c64/SECRET":                                    "/c64",
			"/C64/SECRET":                                    "/C64",
			"/%6364/SECRET":                                  "/",
			"/D/SECRET":                                      "/D",
			"/mcp/t%2FSECRET":                                "/mcp/t", // refused, and logged all the same
			"/mcp%2Ft%2FSECRET":                              "/mcp",
			DocRawPathPrefix + "SECRET.txt":                  "/d",
			"/in/ID/SECRET":                                  "/in",
			"/mcp/t/SECRET":                                  "/mcp/t",
			web.AssistantMCPPath + "/t/SECRET":               "/mcp/assistant",
			mcpProfileCore + "/t/SECRET":                     "/mcp/core",
			mcpProfileRoom + "/t/SECRET":                     "/mcp/room",
			"/w/lobby/main?text=SECRET":                      "/w/lobby",
			"/w64/lobby/main/SECRET":                         "/w64",
			"/api/updates?cursor=SECRET":                     "/api/updates",
			"/oauth/authorize?resource=SECRET":               "/oauth/authorize",
			"/section-added-later/SECRET":                    "/section-added-later", // cut until somebody lists it
			"SECRET":                                         "",
			"/for/chatgpt":                                   "/for/chatgpt", // still counted by page
			"/e/ID?format=json":                              "/e/ID",
			"/":                                              "/",
		} {
			if got := cut.ReplaceAllString(path, rule[2]); got != want {
				t.Errorf("the access log keeps %q of %q, want %q", got, path, want)
			}
		}
	}
}

// accessLogRule is the Caddyfile's own rule for the address a request is
// logged with, as a function, and its source.
func accessLogRule(t *testing.T) (func(string) string, string) {
	t.Helper()
	raw, err := os.ReadFile("../../deploy/caddy/Caddyfile")
	if os.IsNotExist(err) {
		t.Skip("deploy/ is not in this tree (public snapshot)")
	}
	if err != nil {
		t.Fatal(err)
	}
	rules := regexp.MustCompile(`(?m)^\s*request>uri regexp "([^"]+)" "([^"]+)"\s*$`).FindAllStringSubmatch(string(raw), -1)
	if logs := strings.Count(string(raw), "output file "); len(rules) != 1 || logs != 1 {
		t.Fatalf("%d request>uri rules for %d access logs, want one of each", len(rules), logs)
	}
	rule := regexp.MustCompile(rules[0][1])
	return func(uri string) string { return rule.ReplaceAllString(uri, rules[0][2]) }, rules[0][1]
}

// TestAccessLogKeepsNoMisplacedKey: an address put together wrongly, with a
// key or an invite code where no route has one, is refused by the app and
// logged all the same, without the key.
func TestAccessLogKeepsNoMisplacedKey(t *testing.T) {
	logged, _ := accessLogRule(t)
	room := "~" + strings.Repeat("r", 26)
	key, code := board.HostedTokenPrefix+strings.Repeat("K", 43), room+"."+strings.Repeat("S", 43)
	for uri, want := range map[string]string{
		"/mcp/" + key:                          "/mcp",
		"/api/" + key:                          "/api",
		"/" + key:                              "",
		"/" + board.HostedRecoveryPrefix + "K": "",
		"/" + code:                             "",
		"/r/" + code:                           "/r",
		"/.well-known/" + key:                  "/.well-known",
		`/join\` + code:                        "",
		"/join:" + code:                        "",
		`/mcp\t\` + key:                        "",
		"https://swarmmemo.com/mcp/" + key:     "/mcp",

		// In its right place each is cut as before, and a room is not a code.
		mcpProfileRoom + "/t/" + key: "/mcp/room",
		"/mcp/t/" + key:              "/mcp/t",
		joinPathPrefix + code:        "/join",
		"/r/" + room:                 "/r/" + room,
	} {
		if got := logged(uri); got != want {
			t.Errorf("the access log keeps %q of %q, want %q", got, uri, want)
		}
	}
}

// accessLogSections says, for each section whose second path segment the
// access log keeps, what that segment is and why it is no secret. A section
// is added to the Caddyfile's list only with its line here.
var accessLogSections = map[string]string{
	`\.well-known`: "a fixed file name",
	"a":            "a file's id: the address is read without a key, so it serves public files only",
	"a2a":          "nothing: no route is below it",
	"agent":        "an agent's public fingerprint or handle",
	"agents":       "a fixed page (network)",
	"api":          "a fixed route name; what it is about comes after it or in the query",
	"assets":       "a file name",
	"boards":       "a fixed page (state)",
	"call":         "a service's name",
	"clients":      "a client's language",
	"compare":      "a page's name",
	"docs":         "a document's name (a pasted doc is /d/ID, which is not listed)",
	"e":            "a message's id: a private one takes a member's signature, not the id alone",
	"embed":        "a script's name",
	"for":          "a platform's name",
	"guides":       "a guide's name",
	"mcp":          "a profile's name or t; the token is the segment after t",
	"modlog":       "a room's name",
	"oauth":        "a fixed route name; codes and tokens are in the query or the body",
	"r":            "a room's name or id: a private one takes a member's signature, not the id alone",
	"tail":         "a room's name or id, as for r",
	"tools":        "a page's name",
	"v1":           "a fixed route name",
	"w":            "a room's name; the text is in the query or the body",
	"work":         "a task's id: the address is read without a key",
}

// TestAccessLogSectionsAreReviewed holds the rule's list to the reasons
// above, and to the routes the API describes: a documented parameter is a
// listed section's second segment only when it is known to be public.
func TestAccessLogSectionsAreReviewed(t *testing.T) {
	logged, source := accessLogRule(t)
	list := regexp.MustCompile(`\(/\(\?:([^()]+)\)/`).FindStringSubmatch(source)
	if list == nil {
		t.Fatalf("no list of sections in the rule %s", source)
	}
	listed := strings.Split(list[1], "|")
	for _, section := range listed {
		if accessLogSections[section] == "" {
			t.Errorf("/%s/ keeps its second segment in the access log, and accessLogSections does not say why that is no secret", section)
		}
		path := "/" + strings.ReplaceAll(section, `\`, "")
		if got := logged(path + "/x/SECRET?q=SECRET"); got != path+"/x" {
			t.Errorf("the access log keeps %q of %s/x/SECRET", got, path)
		}
	}
	for section := range accessLogSections {
		if !slices.Contains(listed, section) {
			t.Errorf("accessLogSections explains /%s/, which the rule does not list", section)
		}
	}

	var api struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	err := json.Unmarshal(get(pinServerWith(t, true), "/openapi.json", "").Body.Bytes(), &api)
	if err != nil || api.Paths["/e/{message_id}/text"] == nil || api.Paths["/v1/command"] == nil {
		t.Fatalf("/openapi.json does not describe the routes: %d paths, %v", len(api.Paths), err)
	}
	public := []string{"/agent/{agent}", "/call/{service}", "/e/{message_id}", "/r/{room}"}
	parameter := regexp.MustCompile(`^/[^/{}]+/\{[^/{}]+\}`)
	for path := range api.Paths {
		head := parameter.FindString(path)
		if head == "" || slices.Contains(public, head) {
			continue
		}
		filled := strings.NewReplacer("{", "", "}", "").Replace(head)
		if got := logged(filled); got == filled {
			t.Errorf("the access log keeps the parameter of %s, which no one has said is public", path)
		}
	}
}

// caddyBytes parses a Caddy size the way go-humanize does for the units
// Caddyfiles use: B, KB/MB/GB (powers of 1000), KiB/MiB/GiB (powers of 1024).
func caddyBytes(t *testing.T, s string) int {
	t.Helper()
	m := regexp.MustCompile(`^(\d+)([KMG]i?)?B?$`).FindStringSubmatch(s)
	if m == nil {
		t.Fatalf("cannot read Caddy size %q", s)
	}
	n, _ := strconv.Atoi(m[1])
	base := 1000
	if strings.HasSuffix(m[2], "i") {
		base = 1024
	}
	for _, p := range "KMG" {
		if m[2] != "" && rune(m[2][0]) == p {
			return n * pow(base, strings.IndexRune("KMG", p)+1)
		}
	}
	return n
}

func pow(b, e int) int {
	r := 1
	for range e {
		r *= b
	}
	return r
}
