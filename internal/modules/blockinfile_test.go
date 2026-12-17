package modules

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestBlockinfileEdit(t *testing.T) {
	const b = "# BEGIN app\n"
	const e = "# END app\n"
	const old = b + "old\n" + e
	const next = b + "a\n" + e
	for _, tc := range []struct{ in, block, state, after, before, want string }{
		{"tail", "a", "present", "", "", "tail\n" + next},
		{"# BEGIN app2\nx\n# END app2\n", "a", "present", "", "", "# BEGIN app2\nx\n# END app2\n" + next},
		{" " + b + " " + e, "a", "present", "", "", " " + b + " " + e + next},
		{b + "tail", "a", "present", "", "BOF", next + b + "tail"},
		{e + old, "a", "present", "[", "", e + next},
		{old + old, "a", "present", "", "", old + next},
		{e + "x\n" + b + "tail", "a", "present", "", "", next + "tail"},
		{b + "x\n# END app\r", "", "absent", "", "", b + "x\n# END app\r"},
		{"# BEGIN app\r\nx\r\n# END app", "a\n", "present", "", "", next},
		{"x\r\nx\ntail", "a\n\n", "present", "^x$", "", "x\r\nx\n" + b + "a\n\n" + e + "tail"},
		{old + "tail", "", "present", "", "", "tail"},
		{"x\n" + old + "tail", "a", "absent", "", "", "x\ntail"},
		{old, "", "absent", "", "", ""},
		{b, "", "present", "", "", b},
		{e, "a", "absent", "", "", e},
		{"tail", "", "present", "", "", "tail"},
		{e + "keep\n# BEGIN app", "", "absent", "", "", e + "keep\n# BEGIN app"},
		{old + "keep\n# END app", "a", "present", "", "", next + "keep\n# END app"},
		{"h\nh\r\ntail\n", "a", "present", "^h$", "", "h\n" + next + "h\r\ntail\n"},
	} {
		got, err := editBlock(tc.in, tc.block, "# {mark} app", tc.state, tc.after, tc.before, true)
		require.NoError(t, err)
		require.Equal(t, tc.want, got, tc.in)
	}
}

// Neither may be taken for an empty block, which removes the one in the file
func TestBlockinfileBadArgumentsKeepTheBlock(t *testing.T) {
	_, err := editBlock("# BEGIN app\nold\n# END app\n", "a", "# {mark} app", "presnt", "", "", false)
	require.Error(t, err)
	got, changed := runBlock(t, "x\n", 80, "present")
	require.True(t, changed)
	require.Equal(t, "x\n"+beginMarker+"\n80\n"+endMarker+"\n", got)
}

func TestBlockinfileEmptyCreate(t *testing.T) {
	host := types.Host{Vars: map[string]any{"ansible_connection": "local"}}
	for _, tc := range []struct {
		state          string
		check, changed bool
	}{
		{"present", true, true}, {"present", false, true}, {"absent", false, false},
	} {
		path := filepath.Join(t.TempDir(), "target")
		args := map[string]any{"path": path, "create": true, "state": tc.state, "_check_mode": tc.check}
		r, err := NewBlockinfileModule().Execute(t.Context(), host, args)
		require.NoError(t, err)
		require.True(t, r.Success, r.Error)
		require.Equal(t, tc.changed, r.Changed)
		if tc.check || tc.state == "absent" {
			require.NoFileExists(t, path)
			continue
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Empty(t, data)
	}
}
