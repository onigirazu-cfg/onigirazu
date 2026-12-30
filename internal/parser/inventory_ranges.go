package parser

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

const asciiLetters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
const maxRangeNames = 100000

var errRangeEmpty = errors.New("host range ends before it starts")

var hostRange = regexp.MustCompile(`^\[([0-9]+|[a-zA-Z])?:([0-9]+|[a-zA-Z])(:[0-9]+)?\]`)

// Expand each range in order, keeping the leftmost range outermost. As in
// Ansible, a range of numbers that ends before it starts has no names.
func expandHostRange(pattern string) ([]string, error) {
	names := []string{""}
	for {
		i := strings.IndexByte(pattern, '[')
		if i < 0 {
			break
		}
		prefix := pattern[:i]
		match := hostRange.FindStringSubmatch(pattern[i:])
		if match == nil {
			// A bracketed IPv6 address may have a port after it.
			addr, _, closed := strings.Cut(pattern[i+1:], "]")
			if ip, err := netip.ParseAddr(addr); closed && err == nil && ip.Is6() {
				break
			}
			return nil, errors.New("invalid host range syntax")
		}
		pattern = pattern[i+len(match[0]):]
		first, last := match[1], match[2]
		if first == "" {
			first = "0"
		}
		start, e1 := strconv.Atoi(first)
		end, e2 := strconv.Atoi(last)
		letters := first[0] > '9' && last[0] > '9'
		width := 0
		if letters {
			start, end = strings.IndexByte(asciiLetters, first[0]), strings.IndexByte(asciiLetters, last[0])
		} else if e1 != nil || e2 != nil {
			return nil, errors.New("invalid host range bounds")
		} else if first[0] == '0' && len(first) > 1 {
			if len(first) != len(last) {
				return nil, errors.New("unequal widths in padded host range")
			}
			width = len(first)
		}
		step := 1
		if match[3] != "" {
			var err error
			step, err = strconv.Atoi(match[3][1:])
			if err != nil || step == 0 {
				return nil, errors.New("invalid host range step")
			}
		}
		if end < start {
			if letters {
				return nil, errRangeEmpty
			}
			return nil, nil
		}
		// Check the product before allocating, even for multiple ranges.
		if (end-start)/step >= maxRangeNames/len(names) {
			return nil, fmt.Errorf("host range expands to more than %d names", maxRangeNames)
		}
		count := (end-start)/step + 1
		expanded := make([]string, 0, len(names)*count)
		for _, name := range names {
			for n := range count {
				i := start + n*step
				var value string
				if letters {
					value = asciiLetters[i : i+1]
				} else {
					value = fmt.Sprintf("%0*d", width, i)
				}
				expanded = append(expanded, name+prefix+value)
			}
		}
		names = expanded
	}
	for i := range names {
		names[i] += pattern
	}
	return names, nil
}

// isHostRange tells whether a name is a range, also a wrong one.
func isHostRange(name string) bool {
	names, err := expandHostRange(name)
	return err != nil || len(names) != 1 || names[0] != name
}

// iniHostField is the name on a host line, without a comment right after it.
func iniHostField(line string) string {
	if i := strings.IndexAny(line, " \t\r#"); i >= 0 {
		return line[:i]
	}
	return line
}

// Only YAML host keys use a port suffix here. INI parses it with the rest of the line.
func yamlRangeNames(key string) ([]string, int, error) {
	names, err := expandHostRange(key)
	if err != nil || len(names) == 1 && names[0] == key {
		return []string{key}, 0, err
	}
	if len(names) == 0 {
		return nil, 0, errRangeEmpty
	}
	if strings.LastIndexByte(key, ':') < strings.LastIndexByte(key, ']') {
		return names, 0, nil
	}
	_, suffix, hasPort := splitIniHostPort(names[0])
	if !hasPort {
		return names, 0, nil
	}
	port, err := strconv.ParseUint(suffix, 10, 16)
	if err != nil || port == 0 {
		return names, 0, nil
	}
	for i, name := range names {
		names[i] = strings.TrimSuffix(name, ":"+suffix)
	}
	return names, int(port), nil
}

func copyRangeValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = copyRangeValue(item)
		}
		return out
	case map[any]any:
		out := make(map[any]any, len(v))
		for k, item := range v {
			out[k] = copyRangeValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = copyRangeValue(item)
		}
		return out
	}
	return value
}
