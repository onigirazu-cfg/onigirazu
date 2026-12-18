package expression

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// pyReplacement turns a Python re.sub replacement into a Go Expand template.
// \1 to \99 and \g<name> are groups, \\ is a backslash, \n and the other
// character escapes and \0 or three octal digits are characters, any other
// backslash before a non-letter stays as written, and $ is plain text.
// A group that the pattern does not have is an error, as in Python.
func pyReplacement(repl string, re *regexp.Regexp) (string, error) {
	var b strings.Builder
	group := func(ref string) error {
		if n, err := strconv.Atoi(ref); err == nil && ref[0] >= '0' && ref[0] <= '9' {
			if n < 0 || n > re.NumSubexp() {
				return fmt.Errorf("regex_replace: invalid group reference %s", ref)
			}
			b.WriteString("${" + strconv.Itoa(n) + "}")
			return nil
		}
		if ref == "" || !slices.Contains(re.SubexpNames()[1:], ref) {
			return fmt.Errorf("regex_replace: unknown group name %q", ref)
		}
		b.WriteString("${" + ref + "}")
		return nil
	}
	char := func(c rune) {
		if c == '$' {
			b.WriteString("$$")
			return
		}
		b.WriteRune(c)
	}
	for i := 0; i < len(repl); i++ {
		c := repl[i]
		if c == '$' {
			b.WriteString("$$")
			continue
		}
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		if i+1 == len(repl) {
			return "", fmt.Errorf("regex_replace: bad escape (end of replacement)")
		}
		i++
		c = repl[i]
		switch {
		case c == '\\':
			b.WriteByte('\\')
		case c == 'g':
			end := strings.IndexByte(repl[i:], '>')
			if i+1 >= len(repl) || repl[i+1] != '<' || end < 0 {
				return "", fmt.Errorf("regex_replace: missing group name after \\g")
			}
			if err := group(repl[i+2 : i+end]); err != nil {
				return "", err
			}
			i += end
		case c == '0' || (isOctal(c) && i+2 < len(repl) && isOctal(repl[i+1]) && isOctal(repl[i+2])):
			// octal character: \0, \0o, \0oo, or three octal digits
			n, j := 0, i
			for j < len(repl) && j < i+3 && isOctal(repl[j]) {
				n = n*8 + int(repl[j]-'0')
				j++
			}
			if n > 0o377 {
				return "", fmt.Errorf("regex_replace: octal escape value \\%s outside of range 0-0o377", repl[i:j])
			}
			char(rune(n))
			i = j - 1
		case c >= '1' && c <= '9':
			j := i + 1
			if j < len(repl) && repl[j] >= '0' && repl[j] <= '9' {
				j++
			}
			if err := group(repl[i:j]); err != nil {
				return "", err
			}
			i = j - 1
		default:
			if r, ok := map[byte]byte{'a': '\a', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v'}[c]; ok {
				b.WriteByte(r)
			} else if c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				return "", fmt.Errorf("regex_replace: bad escape \\%c", c)
			} else {
				// \$ stays a backslash and a plain dollar sign; other bytes,
				// including those of a multi-byte character, are copied
				b.WriteByte('\\')
				if c == '$' {
					b.WriteString("$$")
				} else {
					b.WriteByte(c)
				}
			}
		}
	}
	return b.String(), nil
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }
