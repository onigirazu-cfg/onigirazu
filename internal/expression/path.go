package expression

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	// a.b, a['b'], a["b"], a[0]: a path with literal steps only
	staticPath = regexp.MustCompile(`^[A-Za-z_]\w*(?:\.[A-Za-z_]\w*|\[(?:'[^']*'|"[^"]*"|\d+)\])*$`)
	pathStep   = regexp.MustCompile(`\.?([A-Za-z_]\w*)|\[(?:'([^']*)'|"([^"]*)"|(\d+))\]`)
)

// A debug path may also use a variable as an index, e.g. services[ idx ].
var debugPath = regexp.MustCompile(`^[A-Za-z_]\w*(?:\.[A-Za-z_]\w*|\[\s*(?:'[^']*'|"[^"]*"|\d+|[A-Za-z_]\w*)\s*\])*$`)

// LookupPath walks a variable path with literal steps (a.b, a['b'], a[0]).
// It tells a variable that holds None (value nil, found true) from one that
// does not exist (found false). known is false for a path it cannot walk,
// such as a[i].
func LookupPath(path string, variables map[string]interface{}) (value interface{}, found, known bool) {
	keys := literalKeys(path)
	if len(keys) == 0 {
		return nil, false, false
	}
	name, _ := keys[0].(string)
	value, found = readVariable(variables, name, keys[1:]...)
	return value, found, true
}

// DebugValue preserves the legacy display of absent paths. A missing
// name, map key or list element prints null. Attribute access on a
// non-mapping parent used the diagnostic string instead.
func DebugValue(code string, vars map[string]any) (any, error) {
	if strings.Contains(code, "-") {
		// Prefer an existing dotted key over interpreting a dash as subtraction.
		parts := strings.Split(code, ".")
		if len(parts) > 1 {
			keys := make([]any, 0, len(parts)-1)
			for _, key := range parts[1:] {
				keys = append(keys, key)
			}
			if x, ok := readVariable(vars, parts[0], keys...); ok {
				return Finalize(x)
			}
		}
	}
	// Let the expression parser decode escapes in quoted keys.
	if strings.Contains(code, `\`) {
		return optional(Eval(code, vars))
	}
	value, found, known := LookupPath(code, vars)
	var err error
	if !known {
		value, err = Reference(code, vars)
	} else if !found {
		keys := literalKeys(code)
		if _, attr := keys[len(keys)-1].(string); attr && len(keys) > 1 {
			name, _ := keys[0].(string)
			parent, _ := readVariable(vars, name, keys[1:len(keys)-1]...)
			switch parent.(type) {
			case map[string]any, map[string]string:
			default:
				return "VARIABLE IS NOT DEFINED!", nil
			}
		}
	} else {
		value, err = readEntry(value)
	}
	if err != nil {
		return optional(nil, err)
	}
	return Finalize(value)
}

func literalKeys(path string) []any {
	if !staticPath.MatchString(path) {
		return nil
	}
	steps := pathStep.FindAllStringSubmatch(path, -1)
	keys := make([]interface{}, 0, len(steps))
	for _, m := range steps {
		if m[4] != "" {
			i, err := strconv.Atoi(m[4])
			if err != nil {
				return nil
			}
			keys = append(keys, i)
		} else {
			keys = append(keys, m[1]+m[2]+m[3])
		}
	}
	return keys
}

// IndexPath walks already evaluated values, preserving explicit None.
func IndexPath(value interface{}, keys []interface{}, found bool) (interface{}, bool) {
	if m, ok := value.(*IndexedMap); ok && len(keys) > 0 {
		key, _ := keys[0].(string)
		value, found = m.Lookup(key)
		keys = keys[1:]
	}
	value = force(value)
	for _, key := range keys {
		if _, failed := value.(*EntryError); failed {
			return value, true
		}
		value, found = indexValue(value, key)
		value = force(value)
		if !found {
			return nil, false
		}
	}
	return value, found
}

// jinjaDefined is "path is defined": a variable that holds None is defined
func jinjaDefined(variables map[string]interface{}, path string, fallback interface{}) (bool, error) {
	if v, found, known := LookupPath(path, variables); known {
		if failure, failed := v.(*EntryError); failed {
			_, err := optional(nil, failure)
			return false, err
		}
		return found, nil
	}
	fallback, err := optional(readEntry(fallback))
	return fallback != nil, err
}
