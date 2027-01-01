package compose

import "strings"

// ParseTerminalPart is only for an entire, separate SDK block after the
// first (handwritten) text part. The payload can contain arbitrary markers.
func ParseTerminalPart(part string) (TerminalBlock, bool) {
	header, text, ok := strings.Cut(strings.TrimPrefix(part, "\n\n"), "\n")
	if !ok || text == "" || !strings.HasPrefix(header, "[") || !strings.HasSuffix(header, " · 终端输出]") {
		return TerminalBlock{}, false
	}
	return TerminalBlock{Source: strings.TrimSuffix(header[1:], " · 终端输出]"), Text: text}, true
}

func (in Input) EditableTerminal() []TerminalBlock {
	var blocks []TerminalBlock
	for _, part := range in.TerminalParts {
		if b, ok := ParseTerminalPart(part); ok {
			blocks = append(blocks, b)
		}
	}
	return blocks
}

// Body returns the first SDK text part of a resolved message.
func (in Input) Body() string {
	body := strings.TrimSuffix(in.Text, in.ReferenceHint)
	for i := len(in.TerminalParts) - 1; i >= 0; i-- {
		body = strings.TrimSuffix(body, in.TerminalParts[i])
	}
	return body
}

func (in Input) withoutTerminal() string {
	if len(in.TerminalParts) == 0 || !strings.HasSuffix(in.Text, in.ReferenceHint) {
		return in.Text
	}
	return in.Body() + in.ReferenceHint
}
