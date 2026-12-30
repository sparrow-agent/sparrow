package compose

import (
	"iter"
	"strings"
	"unicode"
)

// Token stores rune offsets for MyGo TextSelection and ReplaceText.
type Token struct {
	Start, End    int
	Prefix, Query string
}

const delimiters = ",;:)]?!，。；：！？、）】」》"

// tokens also accepts unfinished quoted paths while the user is typing.
func tokens(text string) iter.Seq2[Token, bool] {
	return func(visit func(Token, bool) bool) {
		r := []rune(text)
		for i := 0; i < len(r); {
			start := i
			switch {
			case r[i] == '/' && i == 0 && !strings.HasPrefix(text, "//"):
				i++
				for i < len(r) && !unicode.IsSpace(r[i]) {
					i++
				}
				if !visit(Token{start, i, "/", string(r[start+1 : i])}, true) {
					return
				}
			case r[i] == '@' && (i == 0 || unicode.IsSpace(r[i-1])):
				i++
				prefix := "@"
				if i+6 <= len(r) && string(r[i:i+6]) == "image:" {
					prefix = "@image:"
					i += 6
				}
				if i < len(r) && r[i] == '"' {
					i++
					from := i
					for i < len(r) && r[i] != '"' && r[i] != '\n' {
						i++
					}
					path := string(r[from:i])
					closed := i < len(r) && r[i] == '"'
					if closed {
						i++
					}
					if !visit(Token{start, i, prefix, path}, closed) {
						return
					}
					continue
				}
				from := i
				for i < len(r) && !unicode.IsSpace(r[i]) && !strings.ContainsRune(delimiters, r[i]) {
					i++
				}
				if i > from+1 && r[i-1] == '.' && r[i-2] != '.' && r[i-2] != '/' {
					i--
				}
				if !visit(Token{start, i, prefix, string(r[from:i])}, true) {
					return
				}
			default:
				i++
			}
		}
	}
}

func AtCursor(text string, caret int) (Token, bool) {
	for t := range tokens(text) {
		if caret <= t.Start {
			break
		}
		if caret > t.End {
			continue
		}
		lead := t.Start + len(t.Prefix)
		if caret < lead {
			break
		}
		t.Query = strings.Trim(string([]rune(text)[lead:caret]), "\"")
		return t, true
	}
	return Token{}, false
}

func (t Token) Replacement(value string, dir bool, text string) string {
	if t.Prefix != "/" && (strings.IndexFunc(value, unicode.IsSpace) >= 0 || strings.ContainsAny(value, delimiters) || strings.HasSuffix(value, ".")) {
		value = "\"" + value + "\""
	}
	r := []rune(text)
	if !dir && t.End == len(r) {
		value += " "
	}
	return t.Prefix + value
}
