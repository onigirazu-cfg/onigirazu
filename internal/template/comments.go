package template

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

func blockHeader(text string, opts blockOptions) (string, blockOptions, error) {
	header, body, _ := strings.Cut(text, "\n")
	for _, option := range strings.Split(strings.TrimPrefix(header, "#jinja2:"), ",") {
		name, value, ok := strings.Cut(option, ":")
		value = strings.TrimSpace(value)
		on := strings.EqualFold(value, "true")
		if !ok || (!on && !strings.EqualFold(value, "false")) {
			return "", opts, fmt.Errorf("invalid #jinja2 header option")
		}
		switch strings.TrimSpace(name) {
		case "trim_blocks":
			opts.trim = on
		case "lstrip_blocks":
			opts.lstrip = on
		default:
			return "", opts, fmt.Errorf("unsupported #jinja2 header option")
		}
	}
	return body, opts, nil
}

var rawBlock = regexp.MustCompile(`(?s)^\{%[-+]?\s*raw\s*(-?)%\}(.*?)\{%(-?)\s*endraw\s*[-+]?%\}`)

// Scan in source order. A comment can contain arbitrary tags, and raw
// blocks and quoted strings can contain comment delimiters. Placeholders
// keep text on either side from forming a new tag or sharing whitespace.
func extractLiterals(text string, opts blockOptions) (string, []string, error) {
	if !strings.Contains(text, "{#") && !strings.Contains(text, "raw") {
		return text, nil, nil
	}
	var out strings.Builder
	var literals []string
	lineStart := true
	for i := 0; i+1 < len(text); {
		if text[i] != '{' {
			i++
			continue
		}
		tag := text[i:]
		var literal string
		var end int
		if tag[1] == '#' {
			closeAt := strings.Index(tag[2:], "#}")
			if closeAt < 0 {
				return "", nil, fmt.Errorf("missing end of Jinja comment")
			}
			end = closeAt + 4
		} else if m := rawBlock.FindStringSubmatch(tag); m != nil {
			end = len(m[0])
			literal = m[2]
			if m[1] == "-" {
				literal = strings.TrimLeftFunc(literal, unicode.IsSpace)
			}
			if m[3] == "-" {
				literal = strings.TrimRightFunc(literal, unicode.IsSpace)
			} else if opts.lstrip {
				if start := strings.LastIndexByte(literal, '\n') + 1; start > 0 && strings.Trim(literal[start:], " \t") == "" {
					literal = literal[:start]
				}
			}
		} else if tag[1] == '{' || tag[1] == '%' {
			i = exprBlockEnd(text, i+2)
			if i < 0 {
				break
			}
			continue
		} else {
			i++
			continue
		}
		before := text[:i]
		if tag[2] == '-' {
			before = strings.TrimRightFunc(before, unicode.IsSpace)
		} else if opts.lstrip && tag[2] != '+' {
			start := strings.LastIndexByte(before, '\n') + 1
			if (start > 0 || lineStart) && strings.Trim(before[start:], " \t") == "" {
				before = before[:start]
			}
		}
		out.WriteString(before)
		fmt.Fprintf(&out, "\x02%d\x02", len(literals))
		literals = append(literals, literal)
		text = tag[end:]
		lineStart = false
		if tag[end-3] == '-' {
			text = strings.TrimLeftFunc(text, unicode.IsSpace)
		} else if opts.trim && tag[end-3] != '+' {
			lineStart = strings.HasPrefix(text, "\n") || strings.HasPrefix(text, "\r\n")
			if rest, ok := strings.CutPrefix(text, "\r\n"); ok {
				text = rest
			} else {
				text = strings.TrimPrefix(text, "\n")
			}
		}
		// The placeholder hides the trimmed line break from leadingBlockSpace.
		if opts.lstrip && lineStart {
			next := strings.TrimLeft(text, " \t")
			if strings.HasPrefix(next, "{%") && !strings.HasPrefix(next, "{%+") {
				text = next
			}
		}
		i = 0
	}
	out.WriteString(text)
	return out.String(), literals, nil
}
