// Package hostpattern resolves Ansible host patterns against inventory names.
package hostpattern

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var ErrInvalid = errors.New("invalid host pattern")

// Inventory lists hosts and group members in inventory order.
type Inventory struct {
	Hosts  []string
	Groups map[string][]string
}

func (inv Inventory) known(name string) bool {
	_, ok := inv.Groups[name]
	return ok || slices.Contains(inv.Hosts, name)
}

// Parts splits a pattern and orders unions before intersections and exclusions.
func (inv Inventory) Parts(pattern string) []string {
	var plain, intersect, exclude []string
	add := func(part string) {
		switch {
		case part == "!" || part == "&" || part == "":
			return
		case strings.HasPrefix(part, "!"):
			exclude = append(exclude, part)
		case strings.HasPrefix(part, "&"):
			intersect = append(intersect, part)
		default:
			plain = append(plain, part)
		}
	}
	for raw := range strings.SplitSeq(pattern, ",") {
		part := strings.TrimSpace(raw)
		name := part
		if strings.HasPrefix(name, "!") || strings.HasPrefix(name, "&") {
			name = name[1:]
		}
		// in a list with commas the colons belong to the regex, as in Ansible
		regex := strings.HasPrefix(name, "~")
		if regex && strings.Contains(pattern, ",") || !regex && inv.known(name) {
			add(part)
			continue
		}
		// FieldsFunc does not guarantee the order of calls to its predicate.
		start := 0
		bracket := false
		for i, r := range part {
			switch {
			case r == '[' && strings.Contains(part[i:], "]"):
				bracket = true
			case r == ']':
				bracket = false
			case !bracket && (r == ':' || unicode.IsSpace(r)):
				add(strings.TrimSpace(part[start:i]))
				start = i + len(string(r))
			}
		}
		add(part[start:])
	}
	if len(plain) == 0 && len(intersect)+len(exclude) > 0 {
		plain = []string{"all"}
	}
	return append(append(plain, intersect...), exclude...)
}

// Select preserves the first occurrence of each host across unions.
func Select(pattern string, inv Inventory) ([]string, error) {
	var result []string
	seen := map[string]bool{}
	for _, part := range inv.Parts(pattern) {
		op := part[0]
		filter := op == '!' || op == '&'
		if filter {
			part = part[1:]
		}
		names, err := inv.match(part)
		if err != nil {
			return nil, err
		}
		if filter {
			members := make(map[string]bool, len(names))
			for _, name := range names {
				members[name] = true
			}
			exclude := op == '!'
			result = slices.DeleteFunc(result, func(name string) bool { return members[name] == exclude })
			continue
		}
		for _, name := range names {
			if !seen[name] {
				seen[name] = true
				result = append(result, name)
			}
		}
	}
	return result, nil
}

var subscript = regexp.MustCompile(`^(.+)\[(?:(-?[0-9]+)|([0-9]+)[:-]([0-9]*))\]$`)

func (inv Inventory) match(part string) ([]string, error) {
	if strings.HasPrefix(part, "~") {
		re, err := regexp.Compile(part[1:])
		if err != nil {
			return nil, fmt.Errorf("%w %q: %v", ErrInvalid, part, err)
		}
		return inv.enumerate(func(name string) bool {
			pos := re.FindStringIndex(name)
			return len(pos) > 0 && pos[0] == 0
		}), nil
	}
	if group, ok := inv.Groups[part]; ok {
		return group, nil
	}
	if slices.Contains(inv.Hosts, part) {
		return []string{part}, nil
	}
	sub := subscript.FindStringSubmatch(part)
	if sub != nil {
		part = sub[1]
	}
	var names []string
	if group, ok := inv.Groups[part]; ok && !strings.ContainsAny(part, ".?*[") {
		names = group
	} else {
		names = inv.enumerate(glob(part))
	}
	if sub == nil {
		return names, nil
	}
	selected, ok := applySubscript(names, sub)
	if !ok && len(names) > 0 { // all:!web[9] must not run on every host
		return nil, fmt.Errorf("%w %q: %s has %d hosts", ErrInvalid, sub[0], part, len(names))
	}
	return selected, nil
}

// applySubscript reports false for a single index that is out of range.
func applySubscript(names, sub []string) ([]string, bool) {
	if sub[2] != "" {
		i, _ := strconv.Atoi(sub[2])
		if i < 0 {
			i += len(names)
		}
		if i < 0 || i >= len(names) {
			return nil, false
		}
		return names[i : i+1], true
	}
	start, _ := strconv.Atoi(sub[3])
	end := len(names) - 1
	if sub[4] != "" {
		n, _ := strconv.Atoi(sub[4])
		end = min(end, n)
	}
	if start > end {
		return nil, true
	}
	return names[start : end+1], true
}

func (inv Inventory) enumerate(matches func(string) bool) []string {
	members := map[string]bool{}
	for group, hosts := range inv.Groups {
		// In Ansible a* matches the group all too, and with it every host. A glob
		// or regex for some names must not reach the whole inventory.
		if group != "all" && matches(group) {
			for _, name := range hosts {
				members[name] = true
			}
		}
	}
	var names []string
	for _, name := range inv.Hosts {
		if members[name] || matches(name) {
			names = append(names, name)
		}
	}
	return names
}

// Glob matches a whole name.
func Glob(pattern, name string) bool { return glob(pattern)(name) }

// glob compiles a pattern of Python's fnmatch: *, ?, [seq] and [!seq]. A bracket
// that is not closed is an ordinary character.
func glob(pattern string) func(string) bool {
	expr := `(?s)^`
	for i := 0; i < len(pattern); {
		_, size := utf8.DecodeRuneInString(pattern[i:])
		char := pattern[i : i+size]
		i += size
		switch char {
		case "*":
			expr += ".*"
		case "?":
			expr += "."
		case "[":
			set, negated := strings.CutPrefix(pattern[i:], "!")
			end := -1
			if set != "" { // a ] in the first place belongs to the set
				end = strings.Index(set[1:], "]") + 1
			}
			if end <= 0 {
				expr += `\[`
				continue
			}
			i = len(pattern) - len(set) + end + 1
			expr += charClass([]rune(set[:end]), negated)
		default:
			expr += regexp.QuoteMeta(char)
		}
	}
	re, err := regexp.Compile(expr + "$")
	if err != nil { // a pattern that is not valid UTF-8
		return func(name string) bool { return name == pattern }
	}
	return re.MatchString
}

// charClass drops a range that runs backwards and keeps the rest of the set,
// as fnmatch does: [z-a0-9] is [0-9].
func charClass(set []rune, negated bool) string {
	var class strings.Builder
	for i := 0; i < len(set); i++ {
		low, high := set[i], set[i]
		if i+2 < len(set) && set[i+1] == '-' {
			high = set[i+2]
			i += 2
		}
		if low <= high {
			fmt.Fprintf(&class, `\x{%x}-\x{%x}`, low, high)
		}
	}
	switch {
	case class.Len() > 0 && negated:
		return "[^" + class.String() + "]"
	case class.Len() > 0:
		return "[" + class.String() + "]"
	case negated:
		return "."
	default:
		return `[^\x{0}-\x{10ffff}]` // matches nothing
	}
}
