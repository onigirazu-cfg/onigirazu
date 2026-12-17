package expression

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

func serializationFilter(name string) func(...any) (any, error) {
	return func(p ...any) (any, error) { return serialize(nil, name, p...) }
}

func serialize(order *mapOrder, name string, p ...any) (any, error) {
	pos, kw := splitKwargs(p)
	if len(pos) == 0 {
		return nil, fmt.Errorf("%s needs a value", name)
	}
	// positional options as Ansible's signatures take them:
	// to_nice_json(a, indent, sort_keys), to_nice_yaml(a, indent)
	positional := map[string][]string{"to_nice_json": {"indent", "sort_keys"}, "to_nice_yaml": {"indent"}}[name]
	for i, v := range pos[1:] {
		if i < len(positional) {
			if _, set := kw[positional[i]]; set {
				return nil, fmt.Errorf("%s got multiple values for argument %s", name, positional[i])
			}
			kw[positional[i]] = v
		}
	}
	sorted := name != "to_json"
	if v, set := kw["sort_keys"]; set {
		var ok bool
		sorted, ok = v.(bool)
		if !ok {
			return nil, fmt.Errorf("%s: sort_keys must be a boolean", name)
		}
	}
	if sorted {
		order = nil
	}
	indent := 0
	if name == "to_nice_json" {
		indent = 4
	}
	if v, set := kw["indent"]; set && v != nil {
		n, ok := toFloat(v)
		if !ok || n > 10000 || n != float64(int(n)) {
			return nil, fmt.Errorf("%s: invalid indent", name)
		}
		indent = int(n)
		// Python still adds newlines with zero indentation.
		if indent <= 0 {
			indent = -1
		}
	}
	if strings.HasSuffix(name, "json") {
		return pyJSONOrdered(pos[0], indent, order)
	}
	node, err := yamlValue(pos[0], order)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	if indent > 0 {
		enc.SetIndent(indent)
	}
	if err := enc.Encode(node); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.String(), nil
}

// Build mapping nodes explicitly so yaml.v3 does not re-sort their keys.
func yamlValue(value any, order *mapOrder) (*yaml.Node, error) {
	var node yaml.Node
	switch v := value.(type) {
	case map[string]any:
		node.Kind = yaml.MappingNode
		for _, key := range order.names(v) {
			k, err := yamlValue(key, order)
			if err != nil {
				return nil, err
			}
			child, err := yamlValue(v[key], order)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, k, child)
		}
	case []any:
		node.Kind = yaml.SequenceNode
		for _, item := range v {
			child, err := yamlValue(item, order)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, child)
		}
	default:
		if err := node.Encode(value); err != nil {
			return nil, err
		}
	}
	return &node, nil
}
