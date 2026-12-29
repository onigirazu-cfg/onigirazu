package parser

import "strings"

// iniWords splits a host line as Ansible does: shlex.split with comments. Where
// Ansible refuses the line, a quote that never closes and a backslash at the end
// are ordinary characters, and a # inside a word after such a quote is one too.
// The warning tells what was dropped from a value, without the value.
func iniWords(line string) (words []string, warning string) {
	var word strings.Builder
	var quote byte
	inWord, lone := false, false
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
			if lone && inWord {
				word.WriteByte(c)
				break
			}
			if inWord {
				if closed := line[i-1] == '"' || line[i-1] == '\''; !closed && strings.Contains(word.String(), "=") {
					warn("an unquoted # cut a value short")
				}
				words = append(words, word.String())
			}
			return words, warning
		case '\'', '"':
			if quoteEnds(line[i:]) {
				quote = c
			} else {
				lone = true
				word.WriteByte(c)
			}
		case '\\':
			if i+1 < len(line) {
				i++
				warn("an unquoted backslash was removed")
			}
			word.WriteByte(line[i])
		default:
			word.WriteByte(c)
		}
		inWord = true
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, warning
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
