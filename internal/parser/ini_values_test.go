package parser

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIniValueTypes(t *testing.T) {
	for _, tc := range []struct {
		key, text     string
		section, line any // in a :vars section and on a host line, after its quotes
	}{
		{"x", "5", 5, 5},
		{"x", "1.5", 1.5, 1.5},
		{"x", "False", false, false},
		{"x", "None", nil, nil},
		{"x", "true", "true", "true"},
		{"x", "0755", "0755", "0755"},
		{"x", "1.10", "1.10", "1.10"},
		{"x", "1_000", "1_000", "1_000"},
		{"x", "80,443", "80,443", "80,443"},
		{"x", "[80, 443]", []any{80, 443}, []any{80, 443}},
		{"x", "{'a': [1, None]}", map[string]any{"a": []any{1, nil}}, map[string]any{"a": []any{1, nil}}},
		{"x", "{{ y }}", "{{ y }}", "{{ y }}"},
		{"x", "8 # note", 8, "8 # note"},
		{"x", "1.10 # note", "1.10", "1.10 # note"},
		{"x", "text # note", "text # note", "text # note"},
		{"x", `"5"`, "5", "5"},
		{"x", `'a # b' # note`, "a # b", `'a # b' # note`},
		{"x", `'CORP\admin'`, `CORP\admin`, `CORP\admin`},
		{"x", `'-o ProxyCommand="ssh -W %h:%p edge"'`, `-o ProxyCommand="ssh -W %h:%p edge"`, `-o ProxyCommand="ssh -W %h:%p edge"`},
		{"x", "", "", ""},
		{"db_password", "12345", "12345", "12345"},
		{"db_password", "12345 # note", "12345", "12345 # note"},
		{"db_password", "'12345'", "12345", "'12345'"},
		{"x", `'it\'s # b' # note`, "it's # b", `'it\'s # b' # note`},
		{"x", `'C:\Users'`, `C:\Users`, `C:\Users`},
		{"x", "(80),443", "(80),443", "(80),443"},
		{"api_password", `"it"`, "it", `"it"`},
		{"bmc_credential", "False", "False", "False"},
		{"ansible_password", "False", "False", "False"},
		{"ansible_become_pass", "True # note", "True", "True # note"},
		{"api_key", "[1]", "[1]", "[1]"},
		{"password_login", "False", false, false},
	} {
		require.Equal(t, tc.section, iniValue(tc.key, tc.text, true), "%s=%s", tc.key, tc.text)
		require.Equal(t, tc.line, iniValue(tc.key, tc.text, false), "%s=%s", tc.key, tc.text)
	}
}

func TestIniCommentsAfterHeaders(t *testing.T) {
	inv, err := NewInventoryParser(&testLogger{}).parseIniInventory([]byte("[web] # front\napp n=2\n[site:children] # all\nweb # first\n[web:vars]#x\nport = 80\n"))
	require.NoError(t, err)
	require.Equal(t, []string{"web"}, inv.Groups["site"].Children)
	require.Equal(t, map[string]any{"port": 80}, inv.Groups["web"].Vars)
	require.Equal(t, 2, inv.Groups["web"].Hosts["app"].Vars["n"])
}

func TestIniBracketedAddressWithComment(t *testing.T) {
	inv, err := NewInventoryParser(&testLogger{}).parseIniInventory([]byte("[web]\n[2001:db8::1] # target\n"))
	require.NoError(t, err)
	require.Contains(t, inv.Groups["web"].Hosts, "2001:db8::1")
	inv, err = NewInventoryParser(&testLogger{}).parseIniInventory([]byte("[web]\n[a:c] # targets\n"))
	require.NoError(t, err)
	require.Len(t, inv.Groups["web"].Hosts, 3)
}
