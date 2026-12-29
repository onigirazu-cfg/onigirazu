package parser

import "strings"

// iniWords splits a host line as Ansible does: shlex.split with comments. The
// warning tells what was dropped from a value, without the value.
//
// Ansible refuses a line with a quote that never closes or a backslash at the
// end. In such a line a quote opens only at the start of a word or a value, and
// all other quotes, backslashes and # inside words are ordinary characters: a
// lone apostrophe must not hide the settings after it.
func iniWords(line string) (words []string, warning string) {
	words, warning, ok := splitIniWords(line, true)
	if !ok {
		words, warning, _ = splitIniWords(line, false)
	}
	return words, warning
}

func splitIniWords(line string, strict bool) (words []string, warning string, ok bool) {
	var word strings.Builder
	var quote byte
	inWord := false
	warn := func(text string) {
		if warning != "" && warning != text {
			text = warning + " and " + text
		}
		warning = text
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			if quote == '"' && c == '\\' && i+1 < len(line) && (line[i+1] == '"' || line[i+1] == '\\') {
				i++
			}
			word.WriteByte(line[i])
			continue
		}
		switch c {
		case ' ', '\t', '\r', '\n':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
			continue
		case '#':
			if !strict && inWord {
				word.WriteByte(c)
				break
			}
			if inWord {
				if closed := line[i-1] == '"' || line[i-1] == '\''; !closed && strings.Contains(word.String(), "=") {
					warn("an unquoted # cut a value short")
				}
				words = append(words, word.String())
			}
			return words, warning, true
		case '\'', '"':
			if strict || (!inWord || line[i-1] == '=') && quoteEnds(line[i:]) {
				quote = c
			} else {
				word.WriteByte(c)
			}
		case '\\':
			if strict {
				if i++; i == len(line) {
					return nil, "", false
				}
				warn("an unquoted backslash was removed")
			}
			word.WriteByte(line[i])
		default:
			word.WriteByte(c)
		}
		inWord = true
	}
	if quote != 0 {
		return nil, "", false
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, warning, true
}

// quoteEnds tells whether the quote at the start of the text is closed in it.
func quoteEnds(text string) bool {
	for i := 1; i < len(text); i++ {
		switch {
		case text[i] == text[0]:
			return true
		case text[i] == '\\' && text[0] == '"':
			i++
		}
	}
	return false
}
