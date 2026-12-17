package expression

import "testing"

func TestSourceNames(t *testing.T) {
	for _, s := range []string{
		"[] | map('unknown_name')",
		"[1] | map('abs(2) + abs')",
		"[1] | map('lookup')",
		"[] | select('unknown_name')",
		"[] | reject('bad name')",
		"[] | selectattr('x','bad name')",
		"[] | rejectattr('x','bad name')",
	} {
		if _, err := Eval(s, nil); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
}

func TestSourceFilterArguments(t *testing.T) {
	vars := map[string]interface{}{"name": "ansible.builtin.replace",
		"replacement": "x') + ('y"}
	v, err := Eval("['a'] | map(name, 'a', replacement) | first", vars)
	if err != nil || v != vars["replacement"] {
		t.Fatalf("got %v, %v", v, err)
	}
}

func TestSourceOperators(t *testing.T) {
	for op, matches := range map[string]int{"==": 0, "!=": 1, "<": 1, "<=": 1, ">": 0, ">=": 0} {
		for code, want := range map[string]int{
			"[1] | select(op, 2)": matches, "[] | reject(op, 2)": 0,
			"rows | selectattr('n',op,2)": matches, "rows | rejectattr('n',op,2)": 1 - matches,
		} {
			got, err := Eval(code+" | length", map[string]interface{}{"op": op, "rows": []interface{}{map[string]interface{}{"n": 1}}})
			if err != nil || got != want {
				t.Errorf("%s %s: got %v, %v, want %d", code, op, got, err, want)
			}
		}
	}
}
