package parser

import (
	"fmt"
	"slices"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
)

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
	value, literal := expression.PythonLiteral(text, section)
	if !literal {
		return text
	}
	switch v := value.(type) {
	case string:
		if text[0] != '\'' && text[0] != '"' {
			return text
		}
		if !strings.Contains(text, `\`) {
			return v
		}
		// EXAMPLE\tester is a login, not a tab: only the quotes go
		if words, _ := iniWords(text); section && len(words) == 1 {
			return words[0]
		}
		return text
	case bool:
		return v
	}
	written := text
	if section {
		written = strings.TrimSpace(iniBeforeComment(text))
	}
	if iniText(key) {
		return written
	}
	switch v := value.(type) {
	case int, float64:
		if fmt.Sprint(v) != written {
			return written
		}
	case []any:
		// 80,443 is a tuple in Python, but people split it as text
		if written[0] != '[' && written[0] != '(' {
			return written
		}
	}
	return value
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
