package roomwire

import (
	"regexp"
	"strings"
)

const linePrefix = "| "

var (
	// terminalRE are terminal sequences, whole: a control sequence, a string
	// sequence closed on its own line, and a short escape.
	terminalRE = regexp.MustCompile(`(?:\x1b\[|\x{9b})[0-?]*[ -/]*[@-~]` +
		`|(?:\x1b[\]PX^_]|[\x{90}\x{98}\x{9d}\x{9e}\x{9f}])[^\x07\x1b\x{9c}\n\r\x0b\x0c\x{85}\x{2028}\x{2029}]*(?:\x07|\x1b\\|\x{9c})` +
		`|\x1b[ -/]*[0-~]`)
	lineBreakRE = regexp.MustCompile(`\r\n|[\n\r\x0b\x0c\x{85}\x{2028}\x{2029}]`)
	hiddenRE    = regexp.MustCompile(`[\x00-\x09\x0b-\x1f\x7f-\x9f` + blankClass + `]`)
	// tagRE finds an agent_msg tag, opening or closing, after hiddenRE has run,
	// even one spread out with spaces.
	tagRE = regexp.MustCompile(`<(?:[` + spaceClass + `]*/)?[` + spaceClass + `]*` +
		strings.Join(strings.Split(`[aA] [gG] [eE] [nN] [tT] _ [mM] [sS] [gG]`, " "), `[`+spaceClass+`]*`))
)

// Render is the one form in which a message's text enters a prompt. label is
// how the reader names the room (#trip, home#trip, an id), "" for its id.
//
// Every line of the text carries a mark, whatever broke it, so none can be
// read as the envelope's own; no text can open or close an envelope; and what
// a terminal or a model would act on unseen is gone. The display name is never
// shown. A message with the owner's trust is refused: an owner's words never
// travel in this form. So is one with nothing left to show.
func Render(m Message, label string) (string, error) {
	if err := m.Valid(); err != nil {
		return "", err
	}
	if m.From.Trust == TrustOwner {
		return "", &Refusal{Field: "from.trust"}
	}
	if label == "" {
		label = m.Room
	} else if r, ok := ParseRef(label); !ok || r.Kind == RefAgent {
		return "", &Refusal{Field: "room"}
	}
	text := clean(m.Text)
	if strings.TrimSpace(text) == "" {
		return "", &Refusal{Field: "text"}
	}
	// Every value here passed a pattern that holds no quote, bracket or space.
	return `<agent_msg id="` + m.ID + `" room="` + label + `" from="` + m.From.Address + `" kind="` + m.From.Kind +
		`" trust="` + m.From.Trust + `" type="` + m.Type + `">` + "\n" +
		linePrefix + strings.ReplaceAll(text, "\n", "\n"+linePrefix) + "\n</agent_msg>", nil
}

func clean(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = terminalRE.ReplaceAllLiteralString(s, "")
	s = lineBreakRE.ReplaceAllLiteralString(s, "\n")
	s = strings.ReplaceAll(s, "\t", " ")
	s = hiddenRE.ReplaceAllLiteralString(s, "")
	return tagRE.ReplaceAllStringFunc(s, func(tag string) string { return "\u2039" + tag[1:] })
}
