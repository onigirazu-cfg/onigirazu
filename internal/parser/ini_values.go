package parser

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
)

// iniHeaderWithComment is [web:vars] # note, and not a host such as
// [2001:db8::1] or [a:c].
var iniHeaderWithComment = regexp.MustCompile(`^\[[^:\[\]\s]+(:(hosts|children|vars))?\]\s*#`)

// iniText tells whether a variable holds a secret: its value is text, whatever
// it looks like.
func iniText(key string) bool {
	key = strings.ToLower(key)
	return strings.HasSuffix(key, "key") || strings.HasSuffix(key, "pin") ||
		slices.ContainsFunc([]string{"pass", "pwd", "secret", "token", "credential", "psk"}, func(part string) bool {
			return strings.Contains(key, part)
		})
}

// iniValue reads a value of an INI variable as a Python literal, as Ansible
// does. A number is one only when it prints the way it is written: 1.10 and
// 1234_5678 may be a version or an account, so they stay text. In a :vars
// section, the whole value is given as it stands in the file, with its quotes
// and a comment after it.
func iniValue(key, text string, section bool) any {
	if _, quoted := iniQuoted(text, section); quoted && !section && iniText(key) {
		return text // the quotes of the line are gone, any others are its own
	}
	if value, ok := iniQuoted(text, section); ok {
		return value
	}
	value, literal := expression.PythonLiteral(text, section)
	if _, isText := value.(string); !literal || isText {
		return text
	}
	written := text
	if section {
		written = strings.TrimSpace(iniBeforeComment(text))
	}
	switch v := value.(type) {
	case bool:
		if iniSecret(key) {
			return written
		}
		return v
	case int, float64:
		if fmt.Sprint(v) != written {
			return written
		}
	case []any:
		// 80,443 is a tuple in Python, but people split it as text
		if closing := map[byte]byte{'[': ']', '(': ')'}[written[0]]; closing == 0 || written[len(written)-1] != closing {
			return written
		}
	}
	if iniText(key) {
		return written
	}
	return value
}

// iniSecret tells whether a variable is a secret itself, while password_login
// is a switch.
func iniSecret(key string) bool {
	key = strings.ToLower(key)
	return slices.ContainsFunc([]string{"pass", "password", "passwd", "pwd", "secret", "token", "key", "pin", "psk", "credential", "credentials"}, func(end string) bool {
		return strings.HasSuffix(key, end)
	})
}

// iniQuoted is the text of a value that is one quoted string, with a comment
// after it in a :vars section. A backslash escapes only the quote and itself:
// EXAMPLE\tester is a login, not a tab.
func iniQuoted(text string, section bool) (string, bool) {
	if text == "" || text[0] != '\'' && text[0] != '"' {
		return "", false
	}
	var value strings.Builder
	for i := 1; i < len(text); i++ {
		switch {
		case text[i] == '\\' && i+1 < len(text) && (text[i+1] == text[0] || text[i+1] == '\\'):
			i++
			value.WriteByte(text[i])
		case text[i] == text[0]:
			rest := strings.TrimSpace(text[i+1:])
			return value.String(), rest == "" || section && rest[0] == '#'
		default:
			value.WriteByte(text[i])
		}
	}
	return "", false
}

// iniBeforeComment is a literal without the comment after it.
func iniBeforeComment(text string) string {
	var quote byte
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quote != 0 && c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#':
			return text[:i]
		}
	}
	return text
}
