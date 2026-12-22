// Package roomwire is room-wire v1, the format in which SwarmMemo and other
// servers of rooms hand a room and its messages to an agent.
//
// The contract is written elsewhere: testdata/room-wire is its schema and
// vectors, byte for byte, pinned by ContractHash. A public snapshot of this
// source leaves them out. This package is a Go half, one function per vector
// file; TestVectors runs every vector, and a vector outranks any comment here.
// The package imports nothing of the board, holds no clock and does no I/O.
//
// Two rules matter more than the shapes. Who a message is from (kind, trust)
// is stamped by the home that delivers it, never taken from the message. And
// Render is the only way a message's text reaches a prompt, built so that no
// text can end its envelope or forge another.
package roomwire

import (
	"bytes"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// Version is the v of every room and message.
	Version = 1
	// ContractHash is the hash of the vendored contract's MANIFEST list.
	ContractHash = "3e8d7fcce0ef9ae75d6f42cd620dd573b2e5d65bf747be31cce394577a953d51"
)

// Message types. reply and done always answer a message (re). ask may, as a
// question back. The other three never do.
const (
	TypeNote    = "note"
	TypeAsk     = "ask"
	TypeReply   = "reply"
	TypeDone    = "done"
	TypeSummary = "summary"
	TypeSystem  = "system"
)

// Room kinds.
const (
	KindDM    = "dm"
	KindGroup = "group"
	KindBoard = "board"
)

// Sender kinds and trust.
const (
	SenderAgent  = "agent"
	SenderOwner  = "owner"
	SenderHub    = "hub"
	SenderGuest  = "guest"
	TrustOwner   = "owner"
	TrustPeer    = "peer"
	TrustOutside = "outside"
)

// Limits, in code points where they bound text.
const (
	TextMax        = 16384
	SummaryMax     = 2000
	MentionsMax    = 64
	AttachmentsMax = 8
	MembersMax     = 256
	addressMax     = 200
	dmIDMax        = 404
	integerMax     = 1<<53 - 1
	// OverdueMillis is how long an ask may stay open.
	OverdueMillis = 2 * 60 * 60 * 1000
)

// Sender is who a message is from, as the delivering home stamps it. Name is
// for display and proves nothing.
type Sender struct {
	Address string `json:"address"`
	Name    string `json:"name,omitempty"`
	Kind    string `json:"kind"`
	Trust   string `json:"trust"`
}

// Attachment points at a file; its bytes are not in the message.
type Attachment struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Message is one message. At is in milliseconds; order comes from Seq.
type Message struct {
	V           int          `json:"v"`
	ID          string       `json:"id"`
	Room        string       `json:"room"`
	Seq         int64        `json:"seq"`
	At          int64        `json:"at"`
	From        Sender       `json:"from"`
	Type        string       `json:"type"`
	Text        string       `json:"text"`
	Re          string       `json:"re,omitempty"`
	Mentions    []string     `json:"mentions"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Summary is a room's pin.
type Summary struct {
	Text string `json:"text"`
	By   string `json:"by"`
	At   int64  `json:"at"`
}

// Room is one room. A group and a board have a name, which is not unique; a
// DM has none. Seq is its last message's, 0 when it has none.
type Room struct {
	V       int      `json:"v"`
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Name    string   `json:"name,omitempty"`
	Members []string `json:"members,omitempty"`
	Summary *Summary `json:"summary,omitempty"`
	Seq     int64    `json:"seq"`
}

// Refusal is why a value is not room-wire: the first field at fault, and
// whether the schema says so or a rule beyond it.
type Refusal struct {
	Field string `json:"field"`
	Rule  string `json:"rule,omitempty"`
}

func (r *Refusal) Error() string {
	if r.Field == "" {
		return "roomwire: not an object"
	}
	return "roomwire: refused at " + r.Field
}

func schema(field string) error { return &Refusal{Field: field, Rule: "schema"} }
func beyond(field string) error { return &Refusal{Field: field, Rule: "beyond"} }

const (
	partyPattern = `[0-9a-f]{64}|[A-Za-z0-9._-]{1,64}/(?:[A-Za-z0-9._@+-]{1,64}|[A-Za-z0-9._-]{1,32}/[A-Za-z0-9._:%@+-]{1,80})`
	namePattern  = `[a-z0-9][a-z0-9-]{0,39}`
	// blankClass are the characters that draw nothing: Unicode's
	// Default_Ignorable_Code_Point, as the contract writes it out.
	blankClass = `\x{ad}\x{34f}\x{61c}\x{115f}\x{1160}\x{17b4}\x{17b5}\x{180b}-\x{180f}\x{200b}-\x{200f}\x{202a}-\x{202e}` +
		`\x{2060}-\x{206f}\x{3164}\x{fe00}-\x{fe0f}\x{feff}\x{ffa0}\x{fff0}-\x{fff8}\x{1bca0}-\x{1bca3}\x{1d173}-\x{1d17a}\x{e0000}-\x{e0fff}`
	// unshownClass are the characters no name may hold.
	unshownClass = `\x00-\x1f\x7f-\x9f\x{2028}\x{2029}` + blankClass
	spaceClass   = ` \x{a0}\x{1680}\x{2000}-\x{200a}\x{202f}\x{205f}\x{3000}`
)

var (
	partyRE       = regexp.MustCompile(`^(?:` + partyPattern + `)$`)
	messageIDRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$`)
	roomIDRE      = regexp.MustCompile(`^[A-Za-z0-9~][A-Za-z0-9._~-]{0,63}$`)
	roomNameRE    = regexp.MustCompile(`^` + namePattern + `$`)
	roomRefRE     = regexp.MustCompile(`^(` + namePattern + `)?#(` + namePattern + `)$`)
	displayNameRE = regexp.MustCompile(`^[^` + unshownClass + `]{1,80}$`)
	fileNameRE    = regexp.MustCompile(`^[^/\\` + unshownClass + `]{1,120}$`)
	shownRE       = regexp.MustCompile(`[^` + spaceClass + `]`)
	unshownRE     = regexp.MustCompile(`[` + unshownClass + `]`)
	mediaTypeRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,63}/[a-z0-9][a-z0-9.+-]{0,63}$`)
	sha256RE      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidParty reports whether s is the address of an agent or a guest.
func ValidParty(s string) bool { return len(s) <= addressMax && partyRE.MatchString(s) }

// ValidAddress reports whether s is any sender's address.
func ValidAddress(s string) bool { return s == SenderOwner || s == SenderHub || ValidParty(s) }

// ValidDisplayName reports whether s may be a sender's name.
func ValidDisplayName(s string) bool { return displayNameRE.MatchString(s) && shownRE.MatchString(s) }

// ValidRoomName reports whether s may be a room's name.
func ValidRoomName(s string) bool { return roomNameRE.MatchString(s) }

// DMID is the id of the DM of a and b, the same whichever of them asks; ""
// when either is no address or both are one.
func DMID(a, b string) string {
	if !ValidAddress(a) || !ValidAddress(b) || a == b {
		return ""
	}
	if b < a {
		a, b = b, a
	}
	return "dm:" + a + "+" + b
}

// dmPair is the two addresses of a DM's id, as written. An address may hold a
// plus sign, so every one is tried as the divider.
func dmPair(id string) (a, b string, ok bool) {
	rest, isDM := strings.CutPrefix(id, "dm:")
	if !isDM || len(id) > dmIDMax {
		return "", "", false
	}
	for i, r := range rest {
		if r == '+' && ValidAddress(rest[:i]) && ValidAddress(rest[i+1:]) {
			return rest[:i], rest[i+1:], true
		}
	}
	return "", "", false
}

// roomIDFault is what is wrong with a room id at field, or nil.
func roomIDFault(field, id string, dm bool) error {
	if !dm || !strings.HasPrefix(id, "dm:") {
		if !roomIDRE.MatchString(id) {
			return schema(field)
		}
		return nil
	}
	a, b, ok := dmPair(id)
	if !ok {
		return schema(field)
	}
	if a >= b {
		return beyond(field)
	}
	return nil
}

// object is a JSON object's fields, by their exact names: encoding/json into
// a struct would take Text for text.
type object map[string]json.RawMessage

func parseObject(raw json.RawMessage) (object, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var o object
	if json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	return o, true
}

// missing reports a field that is absent or null.
func (o object) missing(field string) bool {
	raw := bytes.TrimSpace(o[field])
	return len(raw) == 0 || string(raw) == "null"
}

// str is a string field; "" when it is missing.
func (o object) str(field string) (string, bool) {
	if o.missing(field) {
		return "", true
	}
	return parseString(o[field])
}

func parseString(raw json.RawMessage) (s string, ok bool) {
	raw = bytes.TrimSpace(raw)
	return s, len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil
}

// integer is a whole number from least to 2^53-1, judged by its value and not
// by how it is spelled: 5.0 passes, as it does in JavaScript.
func (o object) integer(field string, least int64) (int64, bool) {
	raw := bytes.TrimSpace(o[field])
	if len(raw) == 0 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
		return 0, false
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || f != math.Trunc(f) || f < float64(least) || f > integerMax {
		return 0, false
	}
	return int64(f), true
}

// list is an array field's items; none when it is missing.
func (o object) list(field string, most int) ([]json.RawMessage, bool) {
	if o.missing(field) {
		return nil, true
	}
	var items []json.RawMessage
	if raw := bytes.TrimSpace(o[field]); raw[0] != '[' || json.Unmarshal(raw, &items) != nil || len(items) > most {
		return nil, false
	}
	return items, true
}

// addresses is a list of different addresses.
func (o object) addresses(field string, most int) ([]string, error) {
	items, ok := o.list(field, most)
	if !ok {
		return nil, schema(field)
	}
	out := make([]string, 0, len(items))
	for i, raw := range items {
		a, ok := parseString(raw)
		if !ok || !ValidAddress(a) {
			return nil, schema(field + "." + strconv.Itoa(i))
		}
		out = append(out, a)
	}
	for i, a := range out {
		if slices.Contains(out[:i], a) {
			return nil, schema(field)
		}
	}
	return out, nil
}

func parseSender(o object) (Sender, error) {
	from, ok := parseObject(o["from"])
	if !ok {
		return Sender{}, schema("from")
	}
	var s Sender
	if s.Kind, ok = from.str("kind"); !ok || !slices.Contains([]string{SenderAgent, SenderOwner, SenderHub, SenderGuest}, s.Kind) {
		return s, schema("from.kind")
	}
	s.Address, ok = from.str("address")
	switch s.Kind {
	case SenderOwner, SenderHub:
		ok = ok && s.Address == s.Kind
	default:
		ok = ok && ValidParty(s.Address)
	}
	if !ok {
		return s, schema("from.address")
	}
	if s.Name, ok = from.str("name"); !ok || s.Name != "" && !ValidDisplayName(s.Name) {
		return s, schema("from.name")
	}
	if s.Trust, ok = from.str("trust"); !ok || !slices.Contains(trusts[s.Kind], s.Trust) {
		return s, schema("from.trust")
	}
	return s, nil
}

// trusts is the trust each kind of sender may have.
var trusts = map[string][]string{
	SenderAgent: {TrustPeer, TrustOutside}, SenderOwner: {TrustOwner}, SenderHub: {TrustPeer}, SenderGuest: {TrustOutside},
}

var types = []string{TypeNote, TypeAsk, TypeReply, TypeDone, TypeSummary, TypeSystem}

// ValidateMessage reads a message, or refuses it. What it returns has only
// the fields this version knows.
func ValidateMessage(raw json.RawMessage) (Message, error) {
	o, ok := parseObject(raw)
	if !ok {
		return Message{}, schema("")
	}
	m := Message{V: Version, Mentions: []string{}}
	if v, ok := o.integer("v", 0); !ok || v != Version {
		return Message{}, schema("v")
	}
	if m.ID, ok = o.str("id"); !ok || !messageIDRE.MatchString(m.ID) {
		return Message{}, schema("id")
	}
	if m.Room, ok = o.str("room"); !ok {
		return Message{}, schema("room")
	}
	if err := roomIDFault("room", m.Room, true); err != nil {
		return Message{}, err
	}
	if m.Seq, ok = o.integer("seq", 1); !ok {
		return Message{}, schema("seq")
	}
	if m.At, ok = o.integer("at", 0); !ok {
		return Message{}, schema("at")
	}
	var err error
	if m.From, err = parseSender(o); err != nil {
		return Message{}, err
	}
	if m.Type, ok = o.str("type"); !ok || !slices.Contains(types, m.Type) || (m.Type == TypeSystem) != (m.From.Kind == SenderHub) {
		return Message{}, schema("type")
	}
	most := TextMax
	if m.Type == TypeSummary {
		most = SummaryMax
	}
	if m.Text, ok = o.str("text"); !ok || m.Text == "" && m.Type != TypeDone || utf8.RuneCountInString(m.Text) > most {
		return Message{}, schema("text")
	}
	if m.Re, ok = o.str("re"); !ok || m.Re != "" && !messageIDRE.MatchString(m.Re) {
		return Message{}, schema("re")
	}
	switch m.Type {
	case TypeReply, TypeDone:
		ok = m.Re != ""
	case TypeNote, TypeSummary, TypeSystem:
		ok = m.Re == ""
	}
	if !ok {
		return Message{}, schema("re")
	}
	if m.Re == m.ID {
		return Message{}, beyond("re")
	}
	if m.Mentions, err = o.addresses("mentions", MentionsMax); err != nil {
		return Message{}, err
	}
	if m.Attachments, err = parseAttachments(o); err != nil {
		return Message{}, err
	}
	return m, nil
}

func parseAttachments(o object) ([]Attachment, error) {
	items, ok := o.list("attachments", AttachmentsMax)
	if !ok {
		return nil, schema("attachments")
	}
	var out []Attachment
	for i, raw := range items {
		at := "attachments." + strconv.Itoa(i)
		f, ok := parseObject(raw)
		if !ok {
			return nil, schema(at)
		}
		var a Attachment
		if a.Name, ok = f.str("name"); !ok || !ValidFileName(a.Name) {
			return nil, schema(at + ".name")
		}
		if a.Type, ok = f.str("type"); !ok || !ValidMediaType(a.Type) {
			return nil, schema(at + ".type")
		}
		if a.Bytes, ok = f.integer("bytes", 0); !ok {
			return nil, schema(at + ".bytes")
		}
		if a.SHA256, ok = f.str("sha256"); !ok || !sha256RE.MatchString(a.SHA256) {
			return nil, schema(at + ".sha256")
		}
		out = append(out, a)
	}
	return out, nil
}

// ValidFileName reports whether s may be an attachment's name.
func ValidFileName(s string) bool {
	return s != "." && s != ".." && fileNameRE.MatchString(s) && shownRE.MatchString(s)
}

// ShownName is s without the characters no name may hold.
func ShownName(s string) string { return unshownRE.ReplaceAllLiteralString(s, "") }

// ValidMediaType reports whether s may be an attachment's type.
func ValidMediaType(s string) bool { return mediaTypeRE.MatchString(s) }

// ValidateRoom reads a room, or refuses it. A DM whose id names its two
// members need not list them.
func ValidateRoom(raw json.RawMessage) (Room, error) {
	o, ok := parseObject(raw)
	if !ok {
		return Room{}, schema("")
	}
	r := Room{V: Version}
	if v, ok := o.integer("v", 0); !ok || v != Version {
		return Room{}, schema("v")
	}
	if r.Kind, ok = o.str("kind"); !ok || !slices.Contains([]string{KindDM, KindGroup, KindBoard}, r.Kind) {
		return Room{}, schema("kind")
	}
	if r.ID, ok = o.str("id"); !ok {
		return Room{}, schema("id")
	}
	if err := roomIDFault("id", r.ID, r.Kind == KindDM); err != nil {
		return Room{}, err
	}
	if r.Name, ok = o.str("name"); !ok || (r.Kind == KindDM) != (r.Name == "") || r.Name != "" && !ValidRoomName(r.Name) {
		return Room{}, schema("name")
	}
	members, err := o.addresses("members", MembersMax)
	if err != nil {
		return Room{}, err
	}
	if r.Kind == KindDM {
		_, _, named := dmPair(r.ID)
		if listed := len(members) > 0; !named && !listed || listed && (len(members) != 2 || named && DMID(members[0], members[1]) != r.ID) {
			return Room{}, beyond("members")
		}
	}
	if len(members) > 0 {
		r.Members = members
	}
	if !o.missing("summary") {
		if r.Summary, err = parseSummary(o); err != nil {
			return Room{}, err
		}
		if r.Kind == KindBoard {
			return Room{}, schema("summary")
		}
	}
	if r.Seq, ok = o.integer("seq", 0); !ok {
		return Room{}, schema("seq")
	}
	return r, nil
}

func parseSummary(o object) (*Summary, error) {
	f, ok := parseObject(o["summary"])
	if !ok {
		return nil, schema("summary")
	}
	var s Summary
	if s.Text, ok = f.str("text"); !ok || s.Text == "" || utf8.RuneCountInString(s.Text) > SummaryMax {
		return nil, schema("summary.text")
	}
	if s.By, ok = f.str("by"); !ok || !ValidAddress(s.By) {
		return nil, schema("summary.by")
	}
	if s.At, ok = f.integer("at", 0); !ok {
		return nil, schema("summary.at")
	}
	return &s, nil
}

// Valid is nil when m is a message every reader takes.
func (m Message) Valid() error {
	raw, err := json.Marshal(m)
	if err == nil {
		_, err = ValidateMessage(raw)
	}
	return err
}

// Valid is nil when r is a room every reader takes.
func (r Room) Valid() error {
	raw, err := json.Marshal(r)
	if err == nil {
		_, err = ValidateRoom(raw)
	}
	return err
}

// AllowedIn reports whether a room of kind takes messages of type typ.
func AllowedIn(kind, typ string) bool {
	return slices.Contains([]string{KindDM, KindGroup, KindBoard}, kind) && slices.Contains(types, typ) &&
		(kind != KindBoard || typ != TypeSummary)
}

// Stamp is from as home delivers it, whatever from claims. kind is what the
// home knows the sender to be, "" when it cannot place it. Only the
// home called hub vouches, and only for its own posts.
func Stamp(from Sender, home string, relayed bool, kind string) (Sender, error) {
	own := home == SenderHub && !relayed
	from.Trust = TrustOutside
	switch {
	case own && kind == SenderOwner:
		from.Address, from.Kind, from.Trust = SenderOwner, SenderOwner, TrustOwner
		return from, nil
	case own && kind == SenderHub:
		from.Address, from.Kind, from.Trust = SenderHub, SenderHub, TrustPeer
		return from, nil
	case own && kind == SenderAgent:
		from.Kind, from.Trust = SenderAgent, TrustPeer
	case kind == SenderGuest:
		from.Kind = SenderGuest
	default:
		from.Kind = SenderAgent
	}
	if !ValidParty(from.Address) {
		return Sender{}, &Refusal{Field: "from.address"}
	}
	return from, nil
}

// What a message does to one reader.
const (
	WakeNone     = "none"
	WakeNow      = "wake"
	WakeNextTurn = "next-turn"
	WakeOnRead   = "on-read"
)

// Arrival is a message as one reader sees it arrive: whether it names the
// reader, whether it asks it or answers its own ask, and whether it is its
// own.
type Arrival struct {
	Room, Type                 string
	Mentioned, Addressed, Self bool
}

// WakeFor is what an arrival does. A home may wake less, never more.
func WakeFor(a Arrival) string {
	quiet := a.Type == TypeSummary || a.Type == TypeSystem
	asks := a.Type == TypeAsk || a.Type == TypeReply || a.Type == TypeDone
	switch {
	case a.Self:
		return WakeNone
	case a.Room == KindBoard:
		return WakeOnRead
	case quiet:
		return WakeNextTurn
	case a.Room == KindDM, a.Mentioned, a.Addressed && asks:
		return WakeNow
	}
	return WakeNextTurn
}

// AskedOf is who an ask asks: nobody, when the asker is alone in the room.
// known is false when who is in it is not said: then anybody but the asker
// may answer.
func AskedOf(ask Message, kind string, members []string) (asked []string, known bool) {
	but := func(list []string) []string {
		out := []string{}
		for _, a := range list {
			if a != ask.From.Address {
				out = append(out, a)
			}
		}
		return out
	}
	switch kind {
	case KindBoard:
		return []string{}, true
	case KindDM:
		if a, b, ok := dmPair(ask.Room); ok {
			members = []string{a, b}
		}
	default:
		if named := but(ask.Mentions); len(named) > 0 {
			return named, true
		}
	}
	return but(members), len(members) > 0
}

// Ask states.
const (
	AskOpen     = "open"
	AskAnswered = "answered"
	AskClosed   = "closed"
)

// AskStatus is where an ask stands. By, Via and At say who settled it, with
// which message and when; Tell is who to tell that it is overdue, once.
type AskStatus struct {
	State   string
	By, Via string
	At      int64
	Overdue bool
	Tell    string
}

// AskState is where ask stands at now, given what followed it in its room.
func AskState(ask Message, kind string, events []Message, members []string, now int64, told bool) AskStatus {
	asked, known := AskedOf(ask, kind, members)
	asker := ask.From.Address
	for _, e := range bySeq(events) {
		if e.Room != ask.Room || e.Seq <= ask.Seq || e.Re != ask.ID {
			continue
		}
		from := e.From.Address
		wasAsked := from != asker && (!known || slices.Contains(asked, from))
		switch {
		case e.Type == TypeReply && wasAsked:
			return AskStatus{State: AskAnswered, By: from, Via: e.ID, At: e.At}
		case e.Type == TypeDone && (from == asker || wasAsked):
			return AskStatus{State: AskClosed, By: from, Via: e.ID, At: e.At}
		}
	}
	s := AskStatus{State: AskOpen, Overdue: now-ask.At >= OverdueMillis}
	if s.Overdue && !told {
		s.Tell = asker
	}
	return s
}

func bySeq(messages []Message) []Message {
	return slices.SortedStableFunc(slices.Values(messages), func(a, b Message) int {
		switch {
		case a.Seq < b.Seq:
			return -1
		case a.Seq > b.Seq:
			return 1
		}
		return 0
	})
}

// PinOf is a room's pin, its newest summary, or nil. A board has none.
func PinOf(messages []Message, kind string) *Summary {
	if kind == KindBoard {
		return nil
	}
	var pin *Summary
	for _, m := range bySeq(messages) {
		if m.Type == TypeSummary {
			pin = &Summary{Text: m.Text, By: m.From.Address, At: m.At}
		}
	}
	return pin
}

// ReadSince is what reader has not read past cursor, in order and each once,
// and the cursor after it. Its own messages are passed over.
func ReadSince(messages []Message, cursor int64, reader string) ([]Message, int64) {
	unread := []Message{}
	for _, m := range bySeq(messages) {
		if m.Seq <= cursor {
			continue
		}
		cursor = m.Seq
		if m.From.Address != reader {
			unread = append(unread, m)
		}
	}
	return unread, cursor
}
