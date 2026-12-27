package parser

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

const asciiLetters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

var errHostPort = errors.New("invalid host port")

var hostRange = regexp.MustCompile(`\[([0-9]+|[a-zA-Z])?:([0-9]+|[a-zA-Z])(:[0-9]+)?\]`)

// Expand each range in order, keeping the leftmost range outermost.
func expandHostRange(pattern string) ([]string, error) {
	names := []string{""}
	for {
		loc := hostRange.FindStringIndex(pattern)
		if loc == nil {
			for i := range names {
				names[i] += pattern
			}
			return names, nil
		}
		prefix := pattern[:loc[0]]
		parts := strings.Split(pattern[loc[0]+1:loc[1]-1], ":")
		pattern = pattern[loc[1]:]
		if parts[0] == "" {
			parts[0] = "0"
		}
		start, e1 := strconv.Atoi(parts[0])
		end, e2 := strconv.Atoi(parts[1])
		letters := parts[0][0] > '9' && parts[1][0] > '9'
		if letters {
			start, end = strings.IndexByte(asciiLetters, parts[0][0]), strings.IndexByte(asciiLetters, parts[1][0])
		} else if e1 != nil || e2 != nil {
			return nil, fmt.Errorf("invalid host range")
		}
		step := 1
		if len(parts) == 3 {
			step, _ = strconv.Atoi(parts[2])
		}
		if step <= 0 || end < start {
			return nil, fmt.Errorf("invalid host range bounds or step")
		}
		// Check the product before allocating, including for multiple ranges.
		if (end-start)/step >= 1000000/len(names) {
			return nil, fmt.Errorf("host range expands to more than 1000000 names")
		}
		width := 0
		if parts[0][0] == '0' {
			width = len(parts[0])
		}
		var expanded []string
		for _, name := range names {
			for i := start; ; i += step {
				var value string
				if letters {
					value = asciiLetters[i : i+1]
				} else {
					value = fmt.Sprintf("%0*d", width, i)
				}
				expanded = append(expanded, name+prefix+value)
				if end-i < step {
					break
				}
			}
		}
		names = expanded
	}
}

func expandHostPattern(spec string, strictPort bool) ([]string, int, error) {
	var port int
	// Without brackets around it, an IPv6 address range has no port.
	bareIPv6 := !strings.HasPrefix(spec, "[") && strings.Count(hostRange.ReplaceAllString(spec, ""), ":") > 1
	if i := strings.LastIndexByte(spec, ':'); i > strings.LastIndexByte(spec, ']') && !bareIPv6 && !strings.Contains(spec, "://") && net.ParseIP(spec) == nil {
		n, err := strconv.ParseUint(spec[i+1:], 10, 16)
		if err == nil && n > 0 {
			port, spec = int(n), spec[:i]
		} else if strictPort {
			return nil, 0, errHostPort
		}
	}
	if strings.HasPrefix(spec, "[") && strings.HasSuffix(spec, "]") && net.ParseIP(spec[1:len(spec)-1]) != nil {
		spec = spec[1 : len(spec)-1]
	}
	if plain := hostRange.ReplaceAllString(spec, ""); strings.HasPrefix(plain, "[") && strings.HasSuffix(plain, "]") && strings.Count(plain, ":") > 1 {
		spec = spec[1 : len(spec)-1] // an IPv6 range in brackets
	}
	names, err := expandHostRange(spec)
	return names, port, err
}
