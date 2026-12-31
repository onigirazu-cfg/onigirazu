package types

import (
	"errors"
	"strings"
)

// SplitCommandLine splits a command line into words as Python's shlex.split
// does, which Ansible uses: single quotes are literal, a backslash in double
// quotes escapes only " and itself (a shell would also take $ and `), and
// outside quotes it escapes the next char.
// With an error it returns the words up to the end, for the security policy.
// Operators such as > or | stay ordinary words (use shell: true for those).
func SplitCommandLine(line string) ([]string, error) {
	var words []string
	var cur strings.Builder
	inWord := false
	const (
		none = iota
		single
		double
	)
	quote := none
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		switch quote {
		case single:
			if c == '\'' {
				quote = none
			} else {
				cur.WriteRune(c)
			}
		case double:
			switch {
			case c == '"':
				quote = none
			case c == '\\' && i+1 < len(runes) && strings.ContainsRune("\"\\", runes[i+1]):
				i++
				cur.WriteRune(runes[i])
			default:
				cur.WriteRune(c)
			}
		default:
			switch {
			case c == ' ' || c == '\t' || c == '\n':
				if inWord {
					words = append(words, cur.String())
					cur.Reset()
					inWord = false
				}
			case c == '\'':
				quote, inWord = single, true
			case c == '"':
				quote, inWord = double, true
			case c == '\\' && i+1 < len(runes):
				i++
				cur.WriteRune(runes[i])
				inWord = true
			case c == '\\':
				return append(words, cur.String()), errors.New("nothing follows the last backslash of the command")
			default:
				cur.WriteRune(c)
				inWord = true
			}
		}
	}
	if quote != none {
		return append(words, cur.String()), errors.New("unterminated quote in the command")
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words, nil
}
