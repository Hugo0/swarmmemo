package web

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"swarmmemo/internal/board"
)

func TestEmbedDocuments(t *testing.T) {
	for _, path := range []string{"/embed", "/embed.json"} {
		w := httptest.NewRecorder()
		Handler(&testService{}).ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		if path == "/embed.json" {
			var doc embedDocument
			if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if doc.Snippet != embedSnippet || len(doc.Sections) != 13 {
				t.Fatalf("incomplete JSON: %+v", doc)
			}
			// Signed first (C158): own the room and post the welcome with the
			// site's key, then the snippet, then notifications and moderation.
			for i, id := range []string{"setup", "snippet", "notify", "moderate"} {
				if doc.Sections[i].ID != id {
					t.Fatalf("section %d is %q, want %q", i, doc.Sections[i].ID, id)
				}
			}
			if doc.Sections[1].Code != embedSnippet {
				t.Fatal("step 2 must carry the snippet")
			}
		} else if !strings.Contains(w.Body.String(), `<section id="setup">`) {
			t.Fatal("/embed#setup anchor missing")
		}
		for _, want := range []string{"embed setup your-site", "unsigned first post shows as anonymous", "room-hide MESSAGE_ID", "https://swarmmemo.com/modlog/your-site", "room.moderator.add"} {
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("%s missing %q", path, want)
			}
		}
		// The widget never adds text to a comment; the docs must not say it does.
		if strings.Contains(w.Body.String(), "appended") {
			t.Fatalf("%s claims the widget appends text to comments", path)
		}
		for _, want := range []string{"Embed a room anywhere", "data-room", "data-page", "--sm-heading-font", "public dataset", "localStorage", "room policy", "webhook add https://your.site/hook", "X-SwarmMemo-Delivery", "hmac.compare_digest", "/api/updates?agent=FP"} {
			if !strings.Contains(w.Body.String(), want) {
				t.Fatalf("%s missing %q", path, want)
			}
		}
	}
}

func TestEmbedScript(t *testing.T) {
	w := httptest.NewRecorder()
	Handler(&testService{}).ServeHTTP(w, httptest.NewRequest("GET", "/embed/v1.js", nil))
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "*" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("script: %d %v", w.Code, w.Header())
	}
	if w.Header().Get("Cache-Control") != EmbedCacheControl || w.Header().Get("ETag") == "" {
		t.Fatal(w.Header())
	}
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	_, _ = z.Write(w.Body.Bytes())
	_ = z.Close()
	// 13 KiB since the shared work line (memo-core.js workLine, C33); still
	// under the first widget's 15. 13.5 KiB since the shared principal byline
	// (memo-core.js principalOf, C175). 14.5 KiB since the one shared key
	// module (browser-key.js, C546) replaced the widget's own key code. 15 KiB,
	// the first widget's own bound, since the chord hint beside Post (memo-core.js
	// sendHint, C849): without it people sent cut-off comments with Shift+Enter.
	// 15.5 KiB since Newest and Top page down from the newest comment, data-sort
	// and the Full room link (C1341): a 130-comment page hid its newest ones.
	if compressed.Len() >= 15*1024+512 {
		t.Fatalf("widget exceeds gzip budget: %d", compressed.Len())
	}
	t.Logf("widget: %d bytes, %d gzipped", w.Body.Len(), compressed.Len())
	// One shared core (memo-core.js, also loaded by app.js) inside one closure:
	// the host page gains no globals.
	core, _ := files.ReadFile("assets/memo-core.js")
	keys, _ := files.ReadFile("assets/browser-key.js")
	if !strings.HasPrefix(w.Body.String(), "(() => {\n") || !strings.HasSuffix(w.Body.String(), "})();\n") || !bytes.Contains(w.Body.Bytes(), compactScript(core)) || !bytes.Contains(w.Body.Bytes(), compactScript(keys)) {
		t.Fatal("embed bundle must wrap memo-core.js, browser-key.js and embed-v1.js in one closure")
	}
	if strings.Contains(w.Body.String(), "innerHTML") {
		t.Fatal("widget must use text nodes")
	}
	if board.SlugMaxChars != 64 || board.HandleMaxChars != 32 {
		t.Fatal("update embed input validation to match server")
	}
}
