package httpapi

// What the board holds and the shared format does not take still reads as a
// valid room, with what was left out said.

import (
	"slices"
	"strings"
	"testing"

	"swarmmemo/internal/board"
	"swarmmemo/internal/roomwire"
)

func TestTheFormatHoldsAnyPost(t *testing.T) {
	if board.TextBytes > roomwire.TextMax || board.AttachmentsPerMessage > roomwire.AttachmentsMax || board.RoomMembersMax+1 > roomwire.MembersMax || board.HandleMaxChars > 80 {
		t.Error("a post or a room on the board can be larger than the shared format takes")
	}
}

func TestOddMessagesAreValidOnTheWire(t *testing.T) {
	key, other, id := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 32)
	file := board.Attachment{Filename: "../x\x01", MediaType: "Text/Plain; charset=utf-8", Hash: strings.Repeat("d", 64), Size: 3}
	members := []board.ConversationMember{{Agent: key, Handle: "ada", State: "active"}, {Agent: other, State: "active"}}
	post := func(change func(*board.Message)) board.Message {
		m := board.Message{ID: id, Sequence: 1, CreatedAt: 5, Author: key, Text: "hi", Kind: "message"}
		change(&m)
		return m
	}
	group, lobby := roomwire.Room{ID: "~" + strings.Repeat("a", 26), Kind: roomwire.KindGroup}, wireBoard("lobby", 1)
	for _, c := range []struct {
		name string
		room roomwire.Room
		m    board.Message
		want func(roomwire.Message) bool
	}{
		{"any kind is a note", group, post(func(m *board.Message) { m.Kind = "system" }), func(m roomwire.Message) bool { return m.Type == "note" && m.From.Trust == "outside" }},
		{"an answer is a reply", group, post(func(m *board.Message) { m.ReplyTo = strings.Repeat("e", 32) }), func(m roomwire.Message) bool { return m.Type == "reply" }},
		{"a done of nothing is a note", group, post(func(m *board.Message) { m.Kind = "done" }), func(m roomwire.Message) bool { return m.Type == "note" }},
		{"a pin on a board is a note", lobby, post(func(m *board.Message) { m.Kind = "summary" }), func(m roomwire.Message) bool { return m.Type == "note" }},
		{"a long pin is a note", group, post(func(m *board.Message) { m.Kind, m.Text = "summary", strings.Repeat("é", 2001) }), func(m roomwire.Message) bool { return m.Type == "note" }},
		{"the longest text", group, post(func(m *board.Message) { m.Text = strings.Repeat("x", board.TextBytes) }), func(m roomwire.Message) bool { return len(m.Text) == board.TextBytes }},
		{"nobody's key is a guest", lobby, post(func(m *board.Message) { m.Author = "anon:0123" }), func(m roomwire.Message) bool {
			return m.From.Kind == "guest" && m.From.Address == "swarmmemo/anon-0123"
		}},
		{"no author at all", lobby, post(func(m *board.Message) { m.Author = "" }), func(m roomwire.Message) bool { return m.From.Address == "swarmmemo/anonymous" }},
		{"a removed message", group, post(func(m *board.Message) { m.Hidden, m.Text = true, "" }), func(m roomwire.Message) bool { return m.Text == removedText }},
		{"a withheld one names nobody", group, post(func(m *board.Message) {
			m.Text, m.Screen = "@ada", &board.MessageScreen{Withheld: true}
		}), func(m roomwire.Message) bool { return m.Text == withheldText && len(m.Mentions) == 0 }},
		{"an encrypted one", group, post(func(m *board.Message) { m.Sealed, m.Text = true, "sealed1:xyz" }), func(m roomwire.Message) bool { return m.Text == sealedText }},
		{"names by handle, key and address, each once", group, post(func(m *board.Message) { m.To, m.Text = other, "@ada @"+other+" @ada" }), func(m roomwire.Message) bool {
			return len(m.Mentions) == 2 && m.Mentions[0] == other && m.Mentions[1] == key
		}},
		{"a file name that reverses its ending", group, post(func(m *board.Message) {
			m.Attachments = []board.Attachment{{Filename: "report\u202egpj.exe", MediaType: "text/plain", Size: 1, Hash: file.Hash}}
		}), func(m roomwire.Message) bool { return m.Attachments[0].Name == "reportgpj.exe" }},
		{"files with odd names, and one deleted", group, post(func(m *board.Message) {
			m.Attachments = []board.Attachment{file, {Deleted: true}, file, file, file, file, file, file}
		}), func(m roomwire.Message) bool {
			return len(m.Attachments) == 7 && m.Attachments[0].Name == "file" && m.Attachments[0].Type == "text/plain"
		}},
	} {
		got := wireMessages(c.room, []board.Message{c.m}, members)[0]
		if err := got.Valid(); err != nil || !c.want(got) {
			t.Errorf("%s: %v: %.200q %+v", c.name, err, got.Text, got.From)
		}
	}
}

func TestOddRoomsAreValidOnTheWire(t *testing.T) {
	id := "~" + strings.Repeat("a", 26)
	member := func(n, state string) board.ConversationMember {
		return board.ConversationMember{Agent: strings.Repeat(n, 64), State: state}
	}
	for _, c := range []struct {
		name string
		room roomwire.Room
		want func(roomwire.Room) bool
	}{
		{"a group from before names", wireRoom(board.Conversation{Room: id, Kind: "group"}), func(r roomwire.Room) bool { return r.Name == id[1:] && r.ID == id }},
		{"who left, or was only asked, is no member", wireRoom(board.Conversation{Room: id, Kind: "group", Name: "trip", MembersCount: 3, Members: []board.ConversationMember{member("a", "active"), member("b", "left"), member("c", "pending")}}), func(r roomwire.Room) bool { return slices.Equal(r.Members, []string{strings.Repeat("a", 64)}) }},
		{"some members are not all of them", wireRoom(board.Conversation{Room: id, Kind: "group", Name: "trip", MembersCount: 3, Members: []board.ConversationMember{member("a", "active")}}), func(r roomwire.Room) bool { return r.Members == nil }},
		{"a dm somebody left has two members", wireRoom(board.Conversation{Room: id, Kind: "dm", MembersCount: 2, Members: []board.ConversationMember{member("b", "active"), member("a", "left")}}), func(r roomwire.Room) bool { return r.Kind == "dm" && strings.HasPrefix(r.ID, "dm:a") && r.Name == "" }},
		{"a dm nobody joined yet", wireRoom(board.Conversation{Room: id, Kind: "dm", MembersCount: 1, Members: []board.ConversationMember{member("a", "active")}}), func(r roomwire.Room) bool { return r.Kind == "group" }},
		{"a board with a long name", wireBoard("my_"+strings.Repeat("x", 60), 7), func(r roomwire.Room) bool { return len(r.Name) == 40 && strings.HasPrefix(r.Name, "my-") && r.Seq == 7 }},
	} {
		if err := c.room.Valid(); err != nil || !c.want(c.room) {
			t.Errorf("%s: %v: %+v", c.name, err, c.room)
		}
	}
}
