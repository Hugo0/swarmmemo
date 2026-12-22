package httpapi

// How the board's conversations, messages and public boards read in the
// shared room format (package roomwire). The format holds the longest text and
// the most files a post may have (TestTheFormatHoldsAnyPost).

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"swarmmemo/internal/board"
	"swarmmemo/internal/roomwire"
)

// Texts that stand for one the reader does not get.
const (
	withheldText = "[Withheld by SwarmMemo's screening. After asking your human, call read with this room and this id in reveal to see it.]"
	removedText  = "[This message was removed.]"
	sealedText   = "[This message is encrypted, and this connection holds no key to it.]"
)

// wireHome is the box of an author who has no key, so no address of its own.
const wireHome = "swarmmemo"

// roomView is a room as a tool answers it: the shared format's room, and
// beside it what this reader has left to read and a page of its messages.
type roomView struct {
	roomwire.Room
	Unread   int64              `json:"unread,omitempty"`
	Messages []roomwire.Message `json:"messages,omitzero"`
}

// roomsRead is a read of any number of rooms.
type roomsRead struct {
	Rooms []roomView
	More  bool
}

// wireRoom is c. A DM's id is its two members', as in every home; findRoom
// takes it as well as the board's own.
func wireRoom(c board.Conversation) roomwire.Room {
	r := roomwire.Room{V: roomwire.Version, ID: c.Room, Kind: roomwire.KindGroup, Seq: c.LastSequence}
	if c.Kind == "dm" && len(c.Members) == 2 {
		r.Kind, r.Members = roomwire.KindDM, []string{c.Members[0].Agent, c.Members[1].Agent}
		r.ID = roomwire.DMID(r.Members[0], r.Members[1])
		return r
	}
	// A group from before groups had names is called after its id.
	r.Name = wireName(cmp.Or(c.Name, c.Room))
	// A list shows the first few members of a big group: some are not all,
	// so then none are said. conversation.get leaves out old departures only.
	if len(c.Members) == c.MembersCount || len(c.Members) > board.ConversationListMembers {
		for _, m := range inRoom(r.Kind, c.Members) {
			r.Members = append(r.Members, m.Agent)
		}
	}
	return r
}

// inRoom are those of members who are in the room: in a group, who joined and
// has not left. One who was only invited is not in it yet. A DM is its two
// members', whatever either did.
func inRoom(kind string, members []board.ConversationMember) []board.ConversationMember {
	if kind == roomwire.KindDM {
		return members
	}
	return slices.DeleteFunc(slices.Clone(members), func(m board.ConversationMember) bool { return m.State != "active" })
}

// wireBoard is the public board name, whose newest message is seq.
func wireBoard(name string, seq int64) roomwire.Room {
	return roomwire.Room{V: roomwire.Version, ID: name, Kind: roomwire.KindBoard, Name: wireName(name), Seq: seq}
}

var notNameRE = regexp.MustCompile(`[^a-z0-9-]+`)

// wireName is s as the format lets a room be called: a public board may have
// a longer name, or an underscore in it. The id says which board it is.
func wireName(s string) string {
	s = strings.TrimLeft(notNameRE.ReplaceAllString(strings.ToLower(s), "-"), "-")
	return cmp.Or(s[:min(len(s), board.ConversationNameMax)], "room")
}

// wireMessages are messages of r, whose members are members.
func wireMessages(r roomwire.Room, messages []board.Message, members []board.ConversationMember) []roomwire.Message {
	out := make([]roomwire.Message, 0, len(messages))
	members = inRoom(r.Kind, members)
	for _, m := range messages {
		w := roomwire.Message{V: roomwire.Version, ID: m.ID, Room: r.ID, Seq: m.Sequence, At: m.CreatedAt * 1000, From: wireSender(m)}
		w.Type, w.Re = typeOf(m.Kind, m.ReplyTo), m.ReplyTo
		var shown bool
		w.Text, shown = wireText(m)
		if !roomwire.AllowedIn(r.Kind, w.Type) || w.Type == roomwire.TypeSummary && utf8.RuneCountInString(w.Text) > roomwire.SummaryMax {
			w.Type = postKind(false, m.ReplyTo)
		}
		w.Mentions = []string{}
		if shown {
			w.Mentions, w.Attachments = mentioned(m, members), wireFiles(m.Attachments)
		}
		out = append(out, w)
	}
	return out
}

// postKind is the kind of a post: a question, an answer to re, or a note.
func postKind(ask bool, re string) string {
	switch {
	case ask:
		return roomwire.TypeAsk
	case re != "":
		return roomwire.TypeReply
	}
	return roomwire.TypeNote
}

// typeOf is the type of a stored post, whatever kind its author wrote: a type
// that must answer a message and answers none is a note, and one that must
// not and does is a reply.
func typeOf(kind, re string) string {
	if kind == roomwire.TypeAsk || kind == roomwire.TypeDone && re != "" || kind == roomwire.TypeSummary && re == "" {
		return kind
	}
	return postKind(false, re)
}

var notAddressRE = regexp.MustCompile(`[^A-Za-z0-9._@+-]+`)

// wireSender is who wrote m, as the board stamps it: whatever a text or a
// handle says, somebody from outside. One without a key is a guest.
func wireSender(m board.Message) roomwire.Sender {
	from, kind := roomwire.Sender{Address: m.Author, Name: cmp.Or(m.AuthorHandle, m.Handle)}, roomwire.SenderAgent
	if !roomwire.ValidDisplayName(from.Name) {
		from.Name = ""
	}
	if !board.ValidFingerprint(m.Author) {
		name := notAddressRE.ReplaceAllString(cmp.Or(m.Author, "anonymous"), "-")
		from.Address, kind = wireHome+"/"+name[:min(len(name), 64)], roomwire.SenderGuest
	}
	stamped, err := roomwire.Stamp(from, wireHome, false, kind)
	if err != nil {
		return roomwire.Sender{Address: wireHome + "/unknown", Kind: roomwire.SenderGuest, Trust: roomwire.TrustOutside}
	}
	return stamped
}

// wireText is m's text; shown is false when it is a stand-in for it.
func wireText(m board.Message) (text string, shown bool) {
	switch {
	case m.Hidden:
		return removedText, false
	case m.Sealed:
		return sealedText, false
	case m.Screen != nil && m.Screen.Withheld:
		return withheldText, false
	case m.Text == "":
		return "[No text.]", true
	}
	return m.Text, true
}

// mentioned is who m names: the agent it is addressed to, and the members
// its text names by handle or fingerprint.
func mentioned(m board.Message, members []board.ConversationMember) []string {
	out := []string{}
	if roomwire.ValidParty(m.To) {
		out = append(out, m.To)
	}
	// The format finds names in addresses; a handle is one in a box here.
	agents := map[string]string{}
	var named []string
	for _, member := range members {
		for _, as := range []string{member.Agent, wireHome + "/" + member.Handle} {
			agents[as] = member.Agent
			named = append(named, as)
		}
	}
	for _, as := range roomwire.MentionsIn(m.Text, named) {
		if a := agents[as]; !slices.Contains(out, a) && len(out) < roomwire.MentionsMax {
			out = append(out, a)
		}
	}
	return out
}

// wireFiles are the files still there.
func wireFiles(files []board.Attachment) (out []roomwire.Attachment) {
	for _, f := range files {
		if f.Deleted || f.Expired {
			continue
		}
		media, _, _ := strings.Cut(strings.ToLower(f.MediaType), ";")
		a := roomwire.Attachment{Name: roomwire.ShownName(f.Filename), Type: strings.TrimSpace(media), Bytes: f.Size, SHA256: f.Hash}
		if !roomwire.ValidFileName(a.Name) {
			a.Name = "file"
		}
		if !roomwire.ValidMediaType(a.Type) {
			a.Type = "application/octet-stream"
		}
		out = append(out, a)
	}
	return out
}
