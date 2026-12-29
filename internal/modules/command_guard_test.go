package modules

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestCommandGuardPaths(t *testing.T) {
	host := types.Host{Name: "example.com", Address: "192.0.2.1", Vars: map[string]interface{}{"onigirazu_connection": "local"}}
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir("-dir", 0o700))
	require.NoError(t, os.Mkdir("-dir/empty", 0o700))
	require.NoError(t, os.Mkdir("-dir/hidden", 0o700))
	require.NoError(t, os.Symlink("missing", "-dir/link"))
	const prefix = "a 'quote' $(touch X); touch Y; "
	for _, name := range []string{"marker", "é", "hidden/.file", prefix + "b"} {
		require.NoError(t, os.WriteFile(filepath.Join("-dir", name), nil, 0o600))
	}

	for _, m := range []types.Module{NewCommandModule(), NewShellModule()} {
		for _, mode := range []string{"apply", "check"} {
			t.Run(m.GetName()+"/"+mode, func(t *testing.T) {
				check := mode == "check"
				for _, tc := range []struct {
					pattern string
					exists  bool
				}{
					{"marker", true}, {"absent", false}, {"link", true},
					{"empty/.*", false}, {"hidden/*", false}, {"hidden/.*", true},
					{"?", true}, {"??", false},
					{prefix + "*", true}, {prefix + "*c", false},
					{prefix + "?", true}, {prefix + "??", false},
					{prefix + "[ab]", true}, {prefix + "[ac]", false},
					{prefix + "[!a]", true}, {prefix + "[!b]", false},
				} {
					for _, guard := range []string{"creates", "removes"} {
						t.Run(guard+" "+tc.pattern, func(t *testing.T) {
							res, err := m.Execute(t.Context(), host, map[string]interface{}{
								"cmd": "touch ran", "chdir": "-dir", guard: tc.pattern, "_check_mode": check,
							})
							require.NoError(t, err)
							require.True(t, res.Success, res.Error)
							run := tc.exists == (guard == "removes")
							require.Equal(t, run, res.Changed)
							if run && !check {
								require.FileExists(t, "-dir/ran")
								require.NoError(t, os.Remove("-dir/ran"))
							} else {
								require.NoFileExists(t, "-dir/ran")
							}
							require.NoFileExists(t, "-dir/X")
							require.NoFileExists(t, "-dir/Y")
						})
					}
				}
			})
		}
	}
}

func TestCommandGuardFailures(t *testing.T) {
	host := types.Host{Name: "example.com", Address: "192.0.2.1", Vars: map[string]interface{}{"onigirazu_connection": "local"}}
	t.Chdir(t.TempDir())
	for _, check := range []bool{false, true} {
		for _, m := range []types.Module{NewCommandModule(), NewShellModule()} {
			for _, guard := range []string{"creates", "removes"} {
				res, err := m.Execute(t.Context(), host, map[string]interface{}{
					"cmd": "touch ran", "chdir": "missing", guard: "absent", "_check_mode": check,
				})
				require.NoError(t, err)
				require.True(t, res.Failed)
				require.Contains(t, res.Error, "Unable to change directory before execution")
				require.NotContains(t, res.Error, "does not exist")
				require.Contains(t, res.Output["stderr"], "Unable to change directory")
				require.NotEqual(t, 0, res.Output["rc"])
			}
		}
		for _, cmd := range []string{"echo 'oops", "   "} {
			res, err := NewCommandModule().Execute(t.Context(), host, map[string]interface{}{
				"cmd": cmd, "creates": ".", "_check_mode": check,
			})
			require.NoError(t, err)
			require.True(t, res.Failed)
			require.NotContains(t, res.Output, "msg")
		}
	}
	res, err := NewShellModule().Execute(t.Context(), host, map[string]interface{}{
		"cmd": "true; touch ran", "chdir": "missing",
	})
	require.NoError(t, err)
	require.True(t, res.Failed)
	require.NoFileExists(t, "ran")
}

func TestCommandGuardMatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		match         bool
	}{
		{"a//*/b", "a/x/b", true}, {"a/*", "a/x/y", false},
		{"a", "A", false}, {"./..", "./..", true},
		{".*", ".", false}, {".*", "..", false}, {"*", ".a", false},
		{"[.]a", ".a", false}, {".?", ".a", true},
		{"**", "x/y", false}, {"**", "x\ny", true}, {"?", "\n", true},
		{"?", "é", true}, {"?", "ab", false}, {"[à-ê]", "é", true},
		{`\*`, `\hi`, true}, {`\*`, "*", false},
		{"[!a]", "b", true}, {"[!a]", "a", false},
		{"[^a]", "^", true}, {"[^a]", "a", true}, {"[^a]", "b", false},
		{"[]a]", "]", true}, {"[!]]", "]", false}, {"[a-z]", "b", true},
		{"[z-a]", "z", false}, {"[!z-a]", "x", true},
		{"[-a]", "-", true}, {"[a-]", "-", true},
		{"[[:alpha:]]", "b", false}, {"[[:alpha:]]", "a]", true},
		{"[abc", "[abc", true}, {"[?", "[x", true},
		{"(a|b)*", "abc", false}, {"(a|b)*", "(a|b)c", true},
	} {
		_, match := commandGuardPattern(tc.pattern)
		require.Equalf(t, tc.match, match(tc.name), "%q against %q", tc.pattern, tc.name)
	}
}

func TestCommandGuardOutput(t *testing.T) {
	host := types.Host{Name: "example.com", Address: "192.0.2.1", Vars: map[string]interface{}{"onigirazu_connection": "local"}}
	dir := t.TempDir()
	// Stand in for the executor's shell so no real privilege change is needed.
	t.Setenv("PATH", dir)
	for _, tc := range []struct {
		script  string
		failure string
	}{
		{`printf 'profile\n\0marker\0'`, ""},
		{`echo profile; echo 'no output' >&2`, "no output"},
		{`printf '\0'; echo 'access denied' >&2; exit 1`, "access denied"},
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "sh"), []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700))
		res, err := NewCommandModule().Execute(t.Context(), host, map[string]interface{}{
			"cmd": "true", "creates": "marker", "_check_mode": true,
		})
		require.NoError(t, err)
		if tc.failure != "" {
			require.True(t, res.Failed)
			require.Contains(t, res.Error, tc.failure)
			require.NotEqual(t, 0, res.Output["rc"])
		} else {
			require.True(t, res.Success, res.Error)
			require.False(t, res.Changed)
		}
	}
}

// .. after a link leaves the link's target, as os.chdir does
func TestCommandChdirIsPhysical(t *testing.T) {
	host := types.Host{Name: "example.com", Address: "192.0.2.1", Vars: map[string]interface{}{"onigirazu_connection": "local"}}
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "srv", "project"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "srv", "marker"), nil, 0o600))
	require.NoError(t, os.Symlink("srv/project", filepath.Join(dir, "link")))
	for _, m := range []types.Module{NewCommandModule(), NewShellModule()} {
		res, err := m.Execute(t.Context(), host, map[string]interface{}{
			"cmd": "touch ran", "chdir": dir + "/link/..", "creates": "marker",
		})
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)
		require.False(t, res.Changed)

		res, err = m.Execute(t.Context(), host, map[string]interface{}{"cmd": "ls marker", "chdir": dir + "/link/.."})
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)
	}
}
