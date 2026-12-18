package expression

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// literalEnd returns the offset after the closing quote, or -1.
// Tokenize before decoding: even a preserved backslash protects a quote.
func literalEnd(s string) int {
	for i := 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
		} else if s[i] == s[0] {
			return i + 1
		}
	}
	return -1
}

// KeepBackslashes prepares playbook interpolation for the normal decoder.
func KeepBackslashes(code string) string {
	out, _ := rewriteLiterals(code, true, nil)
	return out
}

// ChangedLiterals reports source tokens without evaluating the expression.
func ChangedLiterals(code string) []string {
	var changed []string
	_, _ = rewriteLiterals(code, false, func(lit string) { changed = append(changed, lit) })
	return changed
}

func decodeLiterals(code string) (string, error) { return rewriteLiterals(code, false, nil) }

func rewriteLiterals(code string, keep bool, changed func(string)) (string, error) {
	if !strings.ContainsAny(code, "\\\n\r\t") {
		return code, nil
	}
	var b strings.Builder
	for {
		i := strings.IndexAny(code, "'\"")
		if i < 0 {
			break
		}
		b.WriteString(code[:i])
		code = code[i:]
		end := literalEnd(code)
		if end < 0 {
			return b.String() + code, fmt.Errorf("unterminated string literal")
		}
		lit := code[:end]
		code = code[end:]
		value := lit[1 : end-1]
		if !keep {
			decoded, err := decodeContent(value)
			if changed != nil {
				if err != nil || decoded != value {
					changed(lit)
				}
				continue
			}
			if err != nil {
				return "", err
			}
			value = decoded
		}
		q := lit[0]
		b.WriteByte(q)
		for i := 0; i < len(value); i++ {
			switch c := value[i]; c {
			case q, '\\':
				b.WriteByte('\\')
				b.WriteByte(c)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				b.WriteByte(c)
			}
		}
		b.WriteByte(q)
	}
	b.WriteString(code)
	return b.String(), nil
}

func decodeContent(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		i++ // literalEnd only admits complete pairs
		c := s[i]
		switch c {
		case '\n':
		case '\r':
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
		case 'x', 'u', 'U':
			n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
			digits := s[i+1 : min(i+1+n, len(s))]
			v, err := strconv.ParseUint(digits, 16, 32)
			if len(digits) != n || err != nil {
				return "", fmt.Errorf("truncated \\%c%s escape", c, strings.Repeat("X", n))
			}
			if v > utf8.MaxRune || !utf8.ValidRune(rune(v)) {
				return "", fmt.Errorf("invalid Unicode code point")
			}
			b.WriteRune(rune(v))
			i += n
		case '0', '1', '2', '3', '4', '5', '6', '7':
			v := rune(c - '0')
			for j := 0; j < 2 && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '7'; j++ {
				i++
				v = v*8 + rune(s[i]-'0')
			}
			b.WriteRune(v)
		default:
			if j := strings.IndexByte("\\'\"ntrabfv", c); j >= 0 {
				b.WriteByte("\\'\"\n\t\r\a\b\f\v"[j])
			} else {
				b.WriteByte('\\')
				b.WriteByte(c)
			}
		}
	}
	return b.String(), nil
}
