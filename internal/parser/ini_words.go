package parser

import "strings"

// iniWords splits one host line like shlex.split with comments enabled.
// If shlex would reject the line, it returns the old whitespace split and false.
func iniWords(line string) (words []string, ok bool) {
	words, ok, _ = splitIniWords(line)
	return words, ok
}

// Keep diagnostics separate from the words so a warning never includes a value.
func splitIniWords(line string) (words []string, ok bool, warning string) {
	var word strings.Builder
	var quote byte
	inWord := false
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
			if strings.Contains(word.String(), "=") {
				if warning != "" {
					warning += " and "
				}
				warning += "an unquoted # cut a value short"
			}
			if inWord {
				words = append(words, word.String())
			}
			return words, true, warning
		case '\'', '"':
			quote = c
		case '\\':
			i++
			if i == len(line) {
				return lenientIniWords(line), false, ""
			}
			warning = "an unquoted backslash was removed"
			word.WriteByte(line[i])
		default:
			word.WriteByte(c)
		}
		inWord = true
	}
	if quote != 0 {
		return lenientIniWords(line), false, ""
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, true, warning
}

// Malformed lines retain the old whitespace split and literal quotes.
func lenientIniWords(line string) []string {
	words := strings.Fields(line)
	for i, word := range words {
		if strings.HasPrefix(word, "#") {
			return words[:i]
		}
	}
	return words
}
