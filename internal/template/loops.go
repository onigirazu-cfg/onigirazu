package template

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"sort"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
)

// Jinja for loops are expanded before anything else: the loop source is an
// expression, and the body is rendered once per item with the loop variable
// (and loop.index / index0 / first / last / length) added. As in Ansible's
// template module, the newline right after a for/endfor tag is dropped.

var (
	forTag = regexp.MustCompile(`\{%-?\s*for\s+(\w+)(?:\s*,\s*(\w+))?\s+in\s+(.+?)\s*-?%\}`)
	// any for or endfor tag, to find the matching endfor of nested loops
	loopTag = regexp.MustCompile(`\{%-?\s*(for\s|endfor\s*-?%\})`)
	endTag  = regexp.MustCompile(`\{%-?\s*endfor\s*-?%\}`)
	// `d.items()` and `d | dictsort` give key, value pairs
	itemsCall = regexp.MustCompile(`^(.+?)(?:\.items\(\)|\s*\|\s*dictsort)$`)
)

const loopMark = "\x01"

// expandLoops replaces every top-level for loop with a placeholder and
// returns the rendered loops
func (e *Engine) expandLoops(ctx context.Context, text string, variables map[string]interface{}) (string, []string, error) {
	scan := controlText(text)
	var loops []string
	var out strings.Builder
	for {
		loc := forTag.FindStringSubmatchIndex(scan)
		if loc == nil {
			out.WriteString(text)
			return out.String(), loops, nil
		}
		m := forTag.FindStringSubmatch(scan)
		m[3] = text[loc[6]:loc[7]]
		// trim_blocks: the newline after a block tag goes
		trim := blockOptionsFrom(ctx).trim
		bodyStart := loc[1]
		if trim && bodyStart < len(text) && text[bodyStart] == '\n' {
			bodyStart++
		}
		bodyEnd, afterEnd, err := matchEndfor(scan, bodyStart)
		if err != nil {
			return "", nil, err
		}
		if trim && afterEnd < len(text) && text[afterEnd] == '\n' {
			afterEnd++
		}
		rendered, err := e.renderLoop(ctx, m[1], m[2], m[3], text[bodyStart:bodyEnd], variables)
		if err != nil {
			return "", nil, err
		}
		out.WriteString(text[:loc[0]])
		fmt.Fprintf(&out, "%s%d%s", loopMark, len(loops), loopMark)
		loops = append(loops, rendered)
		text, scan = text[afterEnd:], scan[afterEnd:]
	}
}

// matchEndfor returns where the body ends and where the text after the
// matching endfor tag starts
func matchEndfor(text string, from int) (int, int, error) {
	depth := 1
	pos := from
	for {
		loc := loopTag.FindStringIndex(text[pos:])
		if loc == nil {
			return 0, 0, fmt.Errorf("{%% for %%} without {%% endfor %%}")
		}
		start := pos + loc[0]
		if strings.Contains(text[start:pos+loc[1]], "endfor") {
			depth--
			if depth == 0 {
				end := endTag.FindStringIndex(text[start:])
				return start, start + end[1], nil
			}
		} else {
			depth++
		}
		pos += loc[1]
	}
}

func (e *Engine) renderLoop(ctx context.Context, name, valueName, source, body string, variables map[string]interface{}) (string, error) {
	pairs := false
	if m := itemsCall.FindStringSubmatch(strings.TrimSpace(source)); m != nil && valueName != "" {
		pairs = true
		// Evaluate items() inside Eval, where literal/combine order is known.
		// dictsort deliberately keeps the sorted-map path below.
		if !strings.HasSuffix(strings.TrimSpace(source), ".items()") {
			source = m[1]
		}
	}
	value, err := expression.Eval(source, variables)
	if err != nil {
		return "", fmt.Errorf("for loop over %q: %w", source, err)
	}

	type entry struct{ key, item interface{} }
	var entries []entry
	if dict, ok := value.(map[string]interface{}); ok && (pairs || valueName != "") {
		keys := make([]string, 0, len(dict))
		for k := range dict {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			entries = append(entries, entry{k, dict[k]})
		}
	} else {
		items, err := expression.Items(value)
		if err != nil {
			return "", fmt.Errorf("for loop over %q: %w", source, err)
		}
		for _, item := range items {
			if pair, ok := item.(map[string]interface{}); pairs && ok {
				entries = append(entries, entry{pair["key"], pair["value"]})
			} else {
				entries = append(entries, entry{nil, item})
			}
		}
	}

	var b strings.Builder
	for i, en := range entries {
		vars := make(map[string]interface{})
		for k, v := range variables {
			vars[k] = v
		}
		if valueName != "" {
			vars[name], vars[valueName] = en.key, en.item
		} else {
			vars[name] = en.item
		}
		vars["loop"] = map[string]interface{}{
			"index": i + 1, "index0": i, "length": len(entries),
			"first": i == 0, "last": i == len(entries)-1,
		}
		out, err := e.renderBlocks(ctx, body, e.ExpressionVariables(vars), blockOptionsFrom(ctx))
		if err != nil {
			return "", err
		}
		b.WriteString(out)
	}
	return b.String(), nil
}

func restoreLoops(text string, loops []string) string {
	for i, v := range loops {
		text = strings.Replace(text, fmt.Sprintf("%s%d%s", loopMark, i, loopMark), v, 1)
	}
	return text
}

var goCondition = regexp.MustCompile(`\{%\s*(?:if|elif)\s+(?:(?:eq|ne|lt|gt|le|ge|and|or|not)\s+)?\.`)
var controlTag = regexp.MustCompile(`(?s)\{%\s*(if|elif|else|endif|set|for)\b(.*?)%\}`)

// Select branches before expanding loops or interpolating expressions.
// A loop body gets its own pass once the item has been bound.
func selectBlocks(text string, variables map[string]any, trim bool) (string, map[string]any, error) {
	scan := controlText(text)
	if !controlTag.MatchString(scan) || goCondition.MatchString(scan) {
		return text, variables, nil
	}
	vars := maps.Clone(variables)
	if vars == nil {
		vars = map[string]any{}
	}
	type branch struct{ parent, taken bool }
	var stack []branch
	active := true
	var out strings.Builder
	for {
		loc := controlTag.FindStringSubmatchIndex(scan)
		if loc == nil {
			break
		}
		if active {
			out.WriteString(text[:loc[0]])
		}
		tag, code := text[loc[2]:loc[3]], strings.TrimSpace(text[loc[4]:loc[5]])
		end := loc[1]
		switch tag {
		case "for":
			_, after, err := matchEndfor(scan, end)
			if err != nil {
				return "", nil, err
			}
			if active {
				out.WriteString(text[loc[0]:after])
			}
			text, scan = text[after:], scan[after:]
			continue
		case "set":
			if active {
				name, source, ok := strings.Cut(code, "=")
				if !ok {
					return "", nil, fmt.Errorf("invalid set tag")
				}
				value, err := expression.Reference(source, vars)
				if err != nil {
					return "", nil, fmt.Errorf("set %s: %w", strings.TrimSpace(name), err)
				}
				vars[strings.TrimSpace(name)] = value
			}
		default:
			if tag == "if" {
				stack = append(stack, branch{parent: active})
			}
			if len(stack) == 0 {
				return "", nil, fmt.Errorf("unexpected %s", tag)
			}
			b := &stack[len(stack)-1]
			if tag == "endif" {
				active = b.parent
				stack = stack[:len(stack)-1]
			} else {
				active = b.parent && !b.taken
				if active && tag != "else" {
					holds, err := expression.Condition(code, vars)
					if err != nil {
						return "", nil, err
					}
					active = holds
				}
				b.taken = b.taken || active
			}
		}
		if trim && end < len(text) && text[end] == '\n' {
			end++
		}
		text, scan = text[end:], scan[end:]
	}
	if len(stack) > 0 {
		return "", nil, fmt.Errorf("if without endif")
	}
	out.WriteString(text)
	return out.String(), vars, nil
}
