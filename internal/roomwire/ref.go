package roomwire

import (
	"regexp"
	"slices"
	"strings"
)

// Ref is what a person or an agent typed to name a room or an agent.
type Ref struct {
	Kind    string   `json:"kind"` // agent, room, dm or word
	Address string   `json:"address,omitempty"`
	Home    string   `json:"home,omitempty"`
	Name    string   `json:"name,omitempty"`
	Word    string   `json:"word,omitempty"`
	ID      string   `json:"id,omitempty"`
	Members []string `json:"members,omitempty"`
}

// Ref kinds. A word is a room's id or its bare name: only the list of rooms
// says which.
const (
	RefAgent = "agent"
	RefRoom  = "room"
	RefDM    = "dm"
	RefWord  = "word"
)

// ParseRef reads s exactly as written, spaces and case included; ok is false
// when it names nothing.
func ParseRef(s string) (Ref, bool) {
	if ValidAddress(s) {
		return Ref{Kind: RefAgent, Address: s}, true
	}
	if strings.HasPrefix(s, "dm:") {
		a, b, ok := dmPair(s)
		id := DMID(a, b)
		if !ok || id == "" {
			return Ref{}, false
		}
		return Ref{Kind: RefDM, ID: id, Members: []string{min(a, b), max(a, b)}}, true
	}
	if m := roomRefRE.FindStringSubmatch(s); m != nil {
		return Ref{Kind: RefRoom, Home: m[1], Name: m[2]}, true
	}
	if roomIDRE.MatchString(s) {
		return Ref{Kind: RefWord, Word: s}, true
	}
	return Ref{}, false
}

// Listed is a room in a reader's list. Home is "" for the reader's own.
type Listed struct {
	Room
	Home string
}

// Resolve is the place in rooms of every room ref can mean: one is the
// answer, none is not found, and more is ambiguous, which a caller refuses
// and never guesses between.
func Resolve(ref string, rooms []Listed) []int {
	r, ok := ParseRef(ref)
	if !ok {
		return nil
	}
	var found []int
	for i, room := range rooms {
		var fits bool
		switch r.Kind {
		case RefAgent:
			fits = room.Kind == KindDM && slices.Contains(room.pair(), r.Address)
		case RefDM:
			p := room.pair()
			fits = room.Kind == KindDM && len(p) == 2 && DMID(p[0], p[1]) == r.ID
		case RefRoom:
			fits = room.Kind != KindDM && room.Name == r.Name && room.Home == r.Home
		case RefWord:
			fits = room.ID == r.Word || room.Kind != KindDM && room.Home == "" && room.Name == r.Word
		}
		if fits {
			found = append(found, i)
		}
	}
	return found
}

// pair is a DM's two members, from its id when that says them.
func (r Room) pair() []string {
	if a, b, ok := dmPair(r.ID); ok {
		return []string{a, b}
	}
	return r.Members
}

// mentionRE is an at sign and what follows it that an address can hold.
var mentionRE = regexp.MustCompile(`@[A-Za-z0-9._%:@+/-]+`)

// linkRE is a link from the last character of its scheme to its end.
var linkRE = regexp.MustCompile(`[A-Za-z0-9+.-]://[^\x00-\x20\x7f-\x9f"<>\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}]*`)

// MentionsIn is the members text names, in the order it names them, each
// once: @name is every member with that last part, @box/name exactly one. The
// longest match counts: @builder-2 is not builder. Code spans, links and email
// addresses hold no mentions.
func MentionsIn(text string, members []string) []string {
	out := []string{}
	text = linkRE.ReplaceAllStringFunc(withoutCode(text), func(link string) string { return strings.ReplaceAll(link, "@", " ") })
	for _, at := range mentionRE.FindAllStringIndex(text, -1) {
		if at[0] > 0 && strings.IndexByte(addressBytes, text[at[0]-1]) >= 0 {
			continue
		}
		for name := text[at[0]+1 : at[1]]; name != ""; name = name[:len(name)-1] {
			named := false
			for _, m := range members {
				if m == name || nameOf(m) == name {
					named = true
					if !slices.Contains(out, m) {
						out = append(out, m)
					}
				}
			}
			// What may follow a name as punctuation is let go, one at a time.
			if named || isAlphanumeric(name[len(name)-1]) {
				break
			}
		}
	}
	return out
}

// addressBytes before an at sign make it part of an address.
const addressBytes = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._%+-/@"

func isAlphanumeric(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// nameOf is the name in box/name; "" for an address that has none.
func nameOf(address string) string {
	if _, name, ok := strings.Cut(address, "/"); ok && !strings.Contains(name, "/") {
		return name
	}
	return ""
}

// withoutCode is text with each code span as one space: a run of backticks up
// to the next run of the same length. A run nobody closes is plain text.
func withoutCode(text string) string {
	runs := backticks.FindAllStringIndex(text, -1)
	var b strings.Builder
	last := 0
	for i := 0; i < len(runs); i++ {
		for j := i + 1; j < len(runs); j++ {
			if runs[j][1]-runs[j][0] == runs[i][1]-runs[i][0] {
				b.WriteString(text[last:runs[i][0]] + " ")
				last, i = runs[j][1], j
				break
			}
		}
	}
	return b.String() + text[last:]
}

var backticks = regexp.MustCompile("`+")
