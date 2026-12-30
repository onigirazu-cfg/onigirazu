package expression

import (
	"fmt"
	"strconv"
	"strings"
)

// PythonLiteral reads inventory data without evaluating expressions. Tuples
// use the same representation as lists, as in Ansible's JSON output.
// With comments, text after an unquoted # is ignored.
func PythonLiteral(text string, comments bool) (any, bool) {
	p := literalReader{strings.TrimSpace(text)}
	v, ok := p.value(0)
	if ok && p.take(',') {
		items := []any{v}
		for p.rest != "" && (!comments || p.rest[0] != '#') {
			item, valid := p.value(0)
			if !valid {
				return nil, false
			}
			items = append(items, item)
			if !p.take(',') {
				break
			}
		}
		v = items
	}
	return v, ok && (p.rest == "" || (comments && p.rest[0] == '#'))
}

type literalReader struct{ rest string }

func (p *literalReader) advance(n int) {
	p.rest = strings.TrimLeft(p.rest[n:], " \t")
}

func (p *literalReader) take(c byte) bool {
	if p.rest == "" || p.rest[0] != c {
		return false
	}
	p.advance(1)
	return true
}

func (p *literalReader) value(depth int) (any, bool) {
	if depth > 200 || p.rest == "" {
		return nil, false
	}
	switch c := p.rest[0]; c {
	case '\'', '"':
		end := literalEnd(p.rest)
		if end < 0 {
			return nil, false
		}
		v, err := decodeContent(p.rest[1 : end-1])
		p.advance(end)
		return v, err == nil
	case '[', '(', '{':
		p.advance(1)
		closeChar := map[byte]byte{'[': ']', '(': ')', '{': '}'}[c]
		items := []any{}
		dict := map[string]any{}
		for !p.take(closeChar) {
			v, ok := p.value(depth + 1)
			if !ok {
				return nil, false
			}
			if c == '{' {
				switch v.(type) {
				case []any, map[string]any:
					return nil, false
				}
				if !p.take(':') {
					return nil, false
				}
				value, ok := p.value(depth + 1)
				if !ok {
					return nil, false
				}
				dict[fmt.Sprint(v)] = value
			} else {
				items = append(items, v)
			}
			if !p.take(',') {
				if !p.take(closeChar) {
					return nil, false
				}
				if c == '(' && len(items) == 1 {
					return v, true
				}
				break
			}
		}
		if c == '{' {
			return dict, true
		}
		return items, true
	}
	n := strings.IndexAny(p.rest, " \t,)]}:#")
	if n < 0 {
		n = len(p.rest)
	}
	token := p.rest[:n]
	p.advance(n)
	switch token {
	case "True":
		return true, true
	case "False":
		return false, true
	case "None":
		return nil, true
	}
	unsigned := strings.TrimPrefix(strings.TrimPrefix(token, "-"), "+")
	if strings.ContainsAny(token, ".eE") && !strings.HasPrefix(strings.ToLower(unsigned), "0x") {
		f, err := strconv.ParseFloat(token, 64)
		return f, err == nil
	}
	// ParseInt with base zero also accepts legacy octal, unlike Python 3.
	if len(unsigned) > 1 && unsigned[0] == '0' && !strings.ContainsRune("xXoObB", rune(unsigned[1])) && strings.Trim(unsigned, "0_") != "" {
		return nil, false
	}
	i, err := strconv.ParseInt(token, 0, 0)
	return int(i), err == nil
}
