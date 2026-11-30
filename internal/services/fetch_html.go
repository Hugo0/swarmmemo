package services

import (
	"html"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// HTML to readable text for fetch: a small, bounded tokenizer, not a
// browser. It runs no script, loads nothing and renders nothing: it keeps
// the text of the page with its structure as Markdown (headings, list items,
// numbered for <ol>, paragraphs, preformatted blocks as fenced code, inline
// code in backticks, links as [text](absolute url)) and drops scripts,
// styles, templates, embedded objects and the page's navigation chrome.
// Every loop advances through the input, so the work is linear in its size
// (at most FetchBodyBytes); convertHTML counts it.

// FetchHTMLKept and FetchHTMLDropped are what a fetched HTML page keeps and
// drops, as every page and document that describes fetch says it
// (skippedElements below; TestFetchHTMLWordsMatchTheConverter).
//
// FetchTextKinds is what fetch returns as format "text", as they are: every
// text/ type, the textual application/ types (isTextType) and an untyped or
// octet-stream body that is UTF-8 text (untypedText).
const (
	FetchTextKinds   = "any text file (plain text, Markdown, CSV, YAML, TOML, source code, logs)"
	FetchHTMLKept    = "headings, lists, paragraphs, code blocks, links and a form's text kept"
	FetchHTMLDropped = "scripts, styles, navigation, footers, sidebars, buttons and menus dropped"
)

// skippedElements are left out with everything inside them, and so is any
// element marked role="navigation". <head> and <form> are not here: HTML
// lets a page leave </head> out (example.com does), and many sites wrap
// their whole body in one <form>, so skipping either until its closing tag
// dropped the page. What a head holds converts to nothing anyway (title,
// style and script are raw text, meta and link are void).
var skippedElements = map[string]bool{
	"script": true, "style": true, "noscript": true, "template": true, "svg": true, "math": true,
	"iframe": true, "object": true, "embed": true, "canvas": true, "video": true, "audio": true,
	"nav": true, "footer": true, "aside": true, "select": true, "button": true,
}

// skips says whether an opened element is left out with its content.
func skips(name string, attrs map[string]string) bool {
	return skippedElements[name] || strings.EqualFold(strings.TrimSpace(attrs["role"]), "navigation")
}

// chromeElements are the page chrome among skippedElements (and so is any
// role="navigation" element): they hold menus and links, never the page's
// main content, so a <main> or role="main" opened inside one ends it
// (isMainContent). Scripts, templates and embedded objects never end early,
// nor does a menu with one of them inside.
var chromeElements = map[string]bool{"nav": true, "footer": true, "aside": true}

// inertElements hold content a reader is never shown (a template, the
// fallback of an embedded object), so a menu holding one ends only at its
// own closing tag.
var inertElements = map[string]bool{"template": true, "iframe": true, "object": true, "embed": true, "canvas": true, "video": true, "audio": true, "svg": true, "math": true}

// isMainContent says whether an opened element is the page's main content.
func isMainContent(name string, attrs map[string]string) bool {
	return name == "main" || strings.EqualFold(strings.TrimSpace(attrs["role"]), "main")
}

// rawTextElements hold text up to their own closing tag, never markup.
var rawTextElements = map[string]bool{"script": true, "style": true, "textarea": true, "title": true, "xmp": true, "noscript": true, "template": false}

// blockElements end the line they are on.
var blockElements = map[string]bool{
	"p": true, "div": true, "section": true, "article": true, "main": true, "header": true, "ul": true, "ol": true,
	"table": true, "dl": true, "dt": true, "dd": true, "figure": true, "figcaption": true, "address": true,
	"details": true, "summary": true, "fieldset": true, "body": true, "html": true, "center": true, "hgroup": true,
}

// htmlTextLimit bounds the text one conversion builds: all of it can be
// paged through with offset (FetchOffsetMax), and a page of short relative
// links cannot grow into megabytes of resolved URLs. It counts only the text
// kept, so a long skipped prefix (scripts, styles, navigation) costs nothing.
const htmlTextLimit = FetchOffsetMax

// Resolving a link reads the page's URL (up to a few KiB), and when its
// target is refused, its label is empty or its target is shorter than the
// URL, it writes less than it read, so htmlTextLimit does not bound that
// work (C1201: 4 MiB of <a href=(> took 8 s). Each resolution is charged
// what it reads, less what its link writes; once a conversion's charge
// would pass htmlLinkWastePerByte per byte of page plus htmlLinkWasteBase,
// the rest of the page's links are kept as their text alone. A page whose
// links write their URLs never gets near it.
const (
	htmlLinkWastePerByte = 4
	htmlLinkWasteBase    = 1 << 20
)

// pageText is a page converted: its title and its text as Markdown.
type pageText struct {
	Title string
	Text  string
}

// htmlToText converts an HTML document (valid UTF-8) to Markdown text.
// base resolves relative links; nil drops them.
func htmlToText(doc string, base *url.URL) pageText {
	p, _ := convertHTML(doc, base)
	return p
}

// convertHTML is htmlToText with the work it did: one per step of its
// loop, plus every byte its searches and its text handling looked at, plus
// the base URL's length for each link it resolved. The count is what
// TestHTMLToTextIsLinear bounds, so the linear claim above is checked by
// counting, on any machine, not by a clock.
func convertHTML(doc string, base *url.URL) (pageText, int) {
	w := &mdWriter{base: base, wasteMax: htmlLinkWastePerByte*len(doc) + htmlLinkWasteBase}
	if base != nil {
		// What resolving a link against base reads: not its query or
		// fragment, which only an href with no path and no query (such as
		// "//") keeps, and then its link writes them.
		b := *base
		b.RawQuery, b.ForceQuery, b.Fragment, b.RawFragment = "", false, "", ""
		w.baseLen = len(b.String())
	}
	work := 0
	var title strings.Builder
	skip := 0           // depth inside skipped elements
	skipName := ""      // the outermost skipped element
	skipChrome := false // it is page chrome: navigation, a footer, a sidebar
	i := 0
	for i < len(doc) && w.b.Len() < htmlTextLimit {
		work++
		lt := strings.IndexByte(doc[i:], '<')
		work += scanned(doc[i:], lt, 1)
		if lt < 0 {
			if skip == 0 {
				w.text(doc[i:])
			}
			break
		}
		if lt > 0 {
			if skip == 0 {
				w.text(doc[i : i+lt])
			}
			i += lt
		}
		// doc[i] == '<'
		rest := doc[i:]
		switch {
		case strings.HasPrefix(rest, "<!--"):
			end := strings.Index(rest[4:], "-->")
			work += 4 + scanned(rest[4:], end, 3)
			if end < 0 {
				i = len(doc)
			} else {
				i += 4 + end + 3
			}
			continue
		case strings.HasPrefix(rest, "<![CDATA["):
			end := strings.Index(rest, "]]>")
			work += scanned(rest, end, 3)
			if end < 0 {
				i = len(doc)
			} else {
				if skip == 0 {
					w.text(rest[9:end])
				}
				i += end + 3
			}
			continue
		case strings.HasPrefix(rest, "<!") || strings.HasPrefix(rest, "<?"):
			end := strings.IndexByte(rest, '>')
			work += scanned(rest, end, 1)
			if end < 0 {
				i = len(doc)
			} else {
				i += end + 1
			}
			continue
		}
		name, attrs, closing, selfClosing, n := parseTag(rest, &work)
		if n == 0 {
			// Not a tag: a literal '<'.
			if skip == 0 {
				w.text("<")
			}
			i++
			continue
		}
		i += n
		if closing {
			if skip > 0 {
				if name == skipName {
					skip--
					if skip == 0 {
						skipName, skipChrome = "", false
					}
				}
				continue
			}
			w.close(name)
			continue
		}
		if rawTextElements[name] && !selfClosing {
			end := indexCloseTag(doc[i:], name, &work)
			body := doc[i:]
			if end >= 0 {
				body = doc[i : i+end]
				i += end
				gt := strings.IndexByte(doc[i:], '>')
				work += scanned(doc[i:], gt, 1)
				if gt >= 0 {
					i += gt + 1
				} else {
					i = len(doc)
				}
			} else {
				i = len(doc)
			}
			switch {
			case name == "title" && title.Len() == 0:
				work += len(body)
				title.WriteString(collapseSpace(html.UnescapeString(body)))
			case name == "textarea" && skip == 0:
				w.text(body)
			}
			continue
		}
		if skip > 0 {
			if skipChrome && !selfClosing && isMainContent(name, attrs) {
				// A menu left open (a missing </div> or </nav>) never
				// swallows the page's main content: the menu ends here.
				skip, skipName, skipChrome = 0, "", false
				w.open(name, attrs)
				continue
			}
			if inertElements[name] {
				// A template, object or the like inside the menu: what it
				// holds is never shown, so the menu runs to its own end.
				skipChrome = false
			}
			if name == skipName && !selfClosing && !voidElements[name] {
				skip++
			}
			continue
		}
		if skips(name, attrs) && !selfClosing && !voidElements[name] {
			skip, skipName, skipChrome = 1, name, chromeElements[name] || !skippedElements[name]
			continue
		}
		w.open(name, attrs)
	}
	text := w.finish()
	t := title.String()
	if len(t) > 300 {
		t = truncateUTF8(t, 300)
	}
	return pageText{Title: t, Text: text}, work + w.work
}

// scanned is the bytes a search of s looked at that found a match of
// length m at i: up to the match's end, or all of s when i < 0.
func scanned(s string, i, m int) int {
	if i < 0 {
		return len(s)
	}
	return i + m
}

// voidElements never have content or a closing tag.
var voidElements = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true, "input": true,
	"link": true, "meta": true, "param": true, "source": true, "track": true, "wbr": true}

// parseTag reads a tag at the start of s ("<a href=x>", "</p>", "<br/>"):
// its lowercase name, its attributes (only href and the like are used),
// whether it closes or closes itself, and its length; n is 0 when s does
// not start a tag. It adds the bytes it looked at to work.
func parseTag(s string, work *int) (name string, attrs map[string]string, closing, selfClosing bool, n int) {
	i := 1
	if i < len(s) && s[i] == '/' {
		closing = true
		i++
	}
	start := i
	for i < len(s) && isNameByte(s[i]) {
		i++
	}
	if i == start || !isASCIILetter(s[start]) {
		*work += i
		return "", nil, false, false, 0
	}
	name = strings.ToLower(s[start:i])
	for i < len(s) {
		c := s[i]
		switch {
		case c == '>':
			*work += i + 1
			return name, attrs, closing, selfClosing, i + 1
		case c == '/':
			selfClosing = true
			i++
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		default:
			selfClosing = false
			ks := i
			for i < len(s) && s[i] != '=' && s[i] != '>' && s[i] != ' ' && s[i] != '\t' && s[i] != '\n' && s[i] != '\r' && s[i] != '/' {
				i++
			}
			key := strings.ToLower(s[ks:i])
			for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
				i++
			}
			val := ""
			if i < len(s) && s[i] == '=' {
				i++
				for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
					i++
				}
				if i < len(s) && (s[i] == '"' || s[i] == '\'') {
					q := s[i]
					end := strings.IndexByte(s[i+1:], q)
					if end < 0 {
						*work += len(s)
						return name, attrs, closing, selfClosing, len(s)
					}
					val = s[i+1 : i+1+end]
					i += end + 2
				} else {
					vs := i
					for i < len(s) && s[i] != '>' && s[i] != ' ' && s[i] != '\t' && s[i] != '\n' && s[i] != '\r' {
						i++
					}
					val = s[vs:i]
				}
			}
			if key == "href" || key == "alt" || key == "role" {
				if attrs == nil {
					attrs = map[string]string{}
				}
				if _, seen := attrs[key]; !seen {
					attrs[key] = html.UnescapeString(val)
				}
			}
			if i == ks { // a stray byte: step over it
				i++
			}
		}
	}
	*work += len(s)
	return name, attrs, closing, selfClosing, len(s)
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isNameByte(c byte) bool {
	return isASCIILetter(c) || c >= '0' && c <= '9' || c == '-' || c == ':' || c == '_'
}

// indexCloseTag finds "</name" (any case) in s, or -1. It adds the bytes
// it looked at to work.
func indexCloseTag(s, name string, work *int) int {
	for i := 0; i+2+len(name) <= len(s); {
		j := strings.Index(s[i:], "</")
		*work += scanned(s[i:], j, 2)
		if j < 0 {
			return -1
		}
		k := i + j
		*work += len(name) // the comparison below
		if k+2+len(name) <= len(s) && strings.EqualFold(s[k+2:k+2+len(name)], name) {
			end := k + 2 + len(name)
			if end == len(s) || !isNameByte(s[end]) {
				return k
			}
		}
		i = k + 2
	}
	return -1
}

// mdWriter builds the Markdown text: whitespace collapsed outside pre,
// blank lines between blocks, at most one blank line in a row.
type mdWriter struct {
	base     *url.URL
	baseLen  int // what resolving a link against base reads (convertHTML)
	work     int // what convertHTML counts: the bytes text, links and finish looked at
	waste    int // link resolutions' charge: what they read less what their links wrote
	wasteMax int // the most waste may reach; links past it are kept as text
	linkCost int // the open link's resolution charge, refunded by what it writes
	b        strings.Builder
	pre      int    // depth inside <pre>
	listPfx  string // the pending list-item or heading prefix
	link     string // the open link's target
	linkText strings.Builder
	inLink   bool
	code     int   // depth inside inline <code>, <kbd> or <samp> outside <pre>
	lists    []int // open lists, innermost last: the next number for <ol>, -1 for <ul>
	space    bool  // a space is pending before the next word
	lineDone bool  // the current line has text
}

func (w *mdWriter) out() *strings.Builder {
	if w.inLink {
		return &w.linkText
	}
	return &w.b
}

func (w *mdWriter) text(raw string) {
	w.work += len(raw)
	s := html.UnescapeString(raw)
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if s == "" {
		return
	}
	if w.inLink {
		if w.linkText.Len() < 4096 {
			w.linkText.WriteString(s)
		}
		return
	}
	if w.pre > 0 {
		w.b.WriteString(s)
		w.lineDone = true
		return
	}
	first, _ := utf8.DecodeRuneInString(s)
	last, _ := utf8.DecodeLastRuneInString(s)
	fields := strings.FieldsFunc(s, isSpace)
	if isSpace(first) && w.lineDone {
		w.space = true
	}
	for i, field := range fields {
		if w.listPfx != "" {
			w.b.WriteString(w.listPfx)
			w.listPfx, w.space = "", false
		}
		if w.space && w.lineDone {
			w.b.WriteByte(' ')
		}
		w.b.WriteString(field)
		w.lineDone = true
		w.space = i < len(fields)-1 || isSpace(last)
	}
}

func isSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' || r == ' '
}

// newline ends the current line; blank makes it a paragraph break.
func (w *mdWriter) newline(blank bool) {
	if w.inLink {
		// Keep explicit line breaks between parts of the plain-text label.
		if w.linkText.Len() < 4096 {
			w.linkText.WriteByte(' ')
		}
		return
	}
	s := w.b.String()
	switch {
	case len(s) == 0:
	case blank && !strings.HasSuffix(s, "\n\n"):
		if strings.HasSuffix(s, "\n") {
			w.b.WriteByte('\n')
		} else {
			w.b.WriteString("\n\n")
		}
	case !blank && !strings.HasSuffix(s, "\n"):
		w.b.WriteByte('\n')
	}
	w.lineDone, w.space = false, false
}

func (w *mdWriter) open(name string, attrs map[string]string) {
	switch name {
	case "br":
		if w.pre > 0 {
			w.out().WriteByte('\n')
			return
		}
		w.newline(false)
	case "hr":
		w.newline(true)
		w.b.WriteString("---")
		w.newline(true)
	case "h1", "h2", "h3", "h4", "h5", "h6":
		w.newline(true)
		w.listPfx = strings.Repeat("#", int(name[1]-'0')) + " "
	case "li":
		w.newline(false)
		w.listPfx = "- "
		if n := len(w.lists); n > 0 {
			w.listPfx = strings.Repeat("  ", min(n-1, 8)) + "- "
			if next := w.lists[n-1]; next > 0 {
				w.listPfx = strings.Repeat("  ", min(n-1, 8)) + strconv.Itoa(next) + ". "
				w.lists[n-1]++
			}
		}
	case "ul", "ol":
		if len(w.lists) == 0 {
			w.newline(true)
		} else {
			w.newline(false)
		}
		if len(w.lists) < 64 {
			if name == "ol" {
				w.lists = append(w.lists, 1)
			} else {
				w.lists = append(w.lists, -1)
			}
		}
	case "code", "kbd", "samp":
		if w.pre > 0 {
			return
		}
		if w.code == 0 {
			w.mark("`", true)
		}
		w.code++
	case "blockquote":
		w.newline(true)
		w.listPfx = "> "
	case "pre":
		w.newline(true)
		if w.pre == 0 {
			w.b.WriteString("```\n")
		}
		w.pre++
	case "tr":
		w.newline(false)
	case "td", "th":
		if w.lineDone {
			w.out().WriteString(" | ")
			w.space = false
		}
	case "a":
		if w.inLink {
			return
		}
		href := linkHref(attrs["href"])
		w.work += len(attrs["href"])
		cost := len(href) + w.baseLen
		if href == "" || w.waste+cost > w.wasteMax {
			return // no link, or the resolution budget is spent: its text alone
		}
		w.work += w.baseLen
		w.waste += cost
		target := resolveLink(w.base, href)
		if target == "" {
			return
		}
		w.linkCost = cost
		if w.space && w.lineDone {
			w.b.WriteByte(' ')
			w.space = false
		}
		w.inLink, w.link = true, target
		w.linkText.Reset()
	case "img":
		w.work += len(attrs["alt"])
		if alt := collapseSpace(attrs["alt"]); alt != "" {
			w.text(" [image: " + alt + "] ")
		}
	default:
		if blockElements[name] || name == "p" {
			w.newline(true)
		}
	}
}

func (w *mdWriter) close(name string) {
	switch name {
	case "a":
		if !w.inLink {
			return
		}
		w.inLink = false
		w.work += w.linkText.Len()
		label := collapseSpace(w.linkText.String())
		if label == "" {
			return
		}
		if w.listPfx != "" {
			w.b.WriteString(w.listPfx)
			w.listPfx = ""
		} else if w.space && w.lineDone {
			w.b.WriteByte(' ')
		}
		md := "[" + strings.NewReplacer("[", "(", "]", ")").Replace(label) + "](" + w.link + ")"
		w.b.WriteString(md)
		w.waste -= min(w.linkCost, len(md))
		w.lineDone, w.space = true, false
	case "pre":
		if w.pre > 0 {
			w.pre--
			if w.pre == 0 {
				if !strings.HasSuffix(w.b.String(), "\n") {
					w.b.WriteByte('\n')
				}
				w.b.WriteString("```")
				w.newline(true)
			}
		}
	case "h1", "h2", "h3", "h4", "h5", "h6", "li", "blockquote", "tr":
		w.listPfx = ""
		w.newline(name != "li" && name != "tr")
	case "ul", "ol":
		if n := len(w.lists); n > 0 {
			w.lists = w.lists[:n-1]
		}
		w.newline(len(w.lists) == 0)
	case "code", "kbd", "samp":
		if w.pre > 0 || w.code == 0 {
			return
		}
		w.code--
		if w.code == 0 {
			w.mark("`", false)
		}
	default:
		if blockElements[name] {
			w.newline(true)
		}
	}
}

// mark writes an inline marker (a backtick): an opening one takes the
// pending space before it, a closing one sits against the text it ends.
// Inside a link it writes nothing: the label stays plain text.
func (w *mdWriter) mark(m string, opening bool) {
	if w.inLink { // a link's label is plain text
		return
	}
	if w.listPfx != "" {
		w.b.WriteString(w.listPfx)
		w.listPfx, w.space = "", false
	}
	if opening && w.space && w.lineDone {
		w.b.WriteByte(' ')
	}
	w.b.WriteString(m)
	w.lineDone = true
	w.space = !opening && w.space
}

func (w *mdWriter) finish() string {
	if w.inLink {
		w.inLink = false
		w.work += w.linkText.Len()
		w.b.WriteString(collapseSpace(w.linkText.String()))
	}
	if w.pre > 0 {
		w.b.WriteString("\n```")
	} else if w.code > 0 {
		w.b.WriteString("`")
	}
	w.work += w.b.Len()
	lines := strings.Split(w.b.String(), "\n")
	out := make([]string, 0, len(lines))
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		if strings.TrimSpace(l) == "" {
			blank++
			if blank > 1 {
				continue
			}
			l = ""
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// resolveLink is href as an absolute http(s) URL, or "" for anything else
// (javascript:, data:, mailto:, a fragment alone).
func resolveLink(base *url.URL, href string) string {
	href = linkHref(href)
	if href == "" {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	u.Fragment = ""
	s := u.String()
	if strings.ContainsAny(s, " ()<>\n") {
		return ""
	}
	return s
}

// linkHref is href as resolveLink parses it, or "" for one it drops
// unparsed: empty, a fragment alone, or over 2048 bytes.
func linkHref(href string) string {
	href = strings.TrimSpace(href)
	if href == "" || strings.HasPrefix(href, "#") || len(href) > 2048 {
		return ""
	}
	return href
}

func collapseSpace(s string) string { return strings.Join(strings.FieldsFunc(s, isSpace), " ") }
