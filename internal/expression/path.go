package expression

import (
	"regexp"
	"strconv"
)

var (
	// a.b, a['b'], a["b"], a[0]: a path with literal steps only
	staticPath = regexp.MustCompile(`^[A-Za-z_]\w*(?:\.[A-Za-z_]\w*|\[(?:'[^']*'|"[^"]*"|\d+)\])*$`)
	pathStep   = regexp.MustCompile(`\.?([A-Za-z_]\w*)|\[(?:'([^']*)'|"([^"]*)"|(\d+))\]`)
)

// LookupPath walks a variable path with literal steps (a.b, a['b'], a[0]).
// It tells a variable that holds None (value nil, found true) from one that
// does not exist (found false). known is false for a path it cannot walk,
// such as a[i].
func LookupPath(path string, variables map[string]interface{}) (value interface{}, found, known bool) {
	if !staticPath.MatchString(path) {
		return nil, false, false
	}
	steps := pathStep.FindAllStringSubmatch(path, -1)
	keys := make([]interface{}, 0, len(steps)-1)
	for _, m := range steps[1:] {
		if m[4] != "" {
			i, err := strconv.Atoi(m[4])
			if err != nil {
				return nil, false, true
			}
			keys = append(keys, i)
		} else {
			keys = append(keys, m[1]+m[2]+m[3])
		}
	}
	value, found = readVariable(variables, steps[0][1], keys...)
	return value, found, true
}

// IndexPath walks already evaluated values, preserving explicit None.
func IndexPath(value interface{}, keys []interface{}, found bool) (interface{}, bool) {
	for _, key := range keys {
		if _, failed := value.(*EntryError); failed {
			return value, true
		}
		value, found = indexValue(value, key)
		if !found {
			return nil, false
		}
	}
	return value, found
}

// jinjaDefined is "path is defined": a variable that holds None is defined
func jinjaDefined(variables map[string]interface{}, path string, fallback interface{}) bool {
	if v, found, known := LookupPath(path, variables); known {
		_, failed := v.(*EntryError)
		return found && !failed
	}
	return fallback != nil
}
