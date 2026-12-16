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
