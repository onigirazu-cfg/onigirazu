package modules

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// one probe for the loop; the items read their capture from it until one
// of them changes something
func TestPrefetchLoop(t *testing.T) {
	dir := t.TempDir()
	a, b, gone := filepath.Join(dir, "a b"), filepath.Join(dir, "it's"), filepath.Join(dir, "none")
	require.NoError(t, os.WriteFile(a, []byte("A\n"), 0o640))
	require.NoError(t, os.Mkdir(b, 0o755))
	host := types.Host{Name: "localhost", Address: "127.0.0.1"}

	lp := PrefetchLoop(context.Background(), host, &types.Task{Module: "copy"}, []string{a, b, gone, a}, false)
	require.NotNil(t, lp)
	ctx := WithLoopProbes(context.Background(), lp)

	// the files change after the prefetch: the items still see the capture
	require.NoError(t, os.Remove(a))
	before := captureBefore(ctx, host, "copy", map[string]interface{}{"dest": a})
	assert.Equal(t, "file", before["kind"])
	assert.Equal(t, "A\n", before["content"])
	assert.Equal(t, "0640", before["mode"])
	assert.Equal(t, "directory", captureBefore(ctx, host, "file", map[string]interface{}{"path": b})["kind"])
	assert.Equal(t, "absent", captureBefore(ctx, host, "file", map[string]interface{}{"path": gone})["kind"])

	// an item changed something: the next ones probe for themselves
	invalidateLoopProbes(ctx)
	assert.Equal(t, "absent", captureBefore(ctx, host, "copy", map[string]interface{}{"dest": a})["kind"])

	// fewer than two distinct paths: nothing to batch
	assert.Nil(t, PrefetchLoop(context.Background(), host, &types.Task{Module: "copy"}, []string{a, a}, false))
}

func TestLoopPathLookupFailure(t *testing.T) {
	ctx := WithPathLookups(t.Context())
	cache := ctx.Value(pathLookupsKey{}).(*pathLookups)
	cache.lookup = func(context.Context, types.Host, []string) (pathValues, error) { return nil, context.DeadlineExceeded }
	task := &types.Task{Module: "file", Args: map[string]any{"path": "~/one"}}
	assert.Nil(t, PrefetchLoop(ctx, pathTestHost(), task, []string{"~/one", "~/two"}, false))
	result, err := NewRegistry().ExecuteTask(ctx, task, pathTestHost(), nil)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.True(t, result.Failed)
	assert.Equal(t, err.Error(), result.Error)
}

func TestLoopRealPath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	link := dir + "/-it's here"
	require.NoError(t, os.Symlink(dir, link))
	require.NoError(t, os.WriteFile(dir+"/f", []byte("v1\n"), 0o600))
	require.NoError(t, os.Mkdir(dir+"/sub", 0o700))
	require.NoError(t, os.Symlink(dir+"/missing", dir+"/broken"))
	paths := []string{link + "/f", link + "/x/y/f", link + "/sub/", link + "/sub/.", link, link + "///", link + "/.//", link + "/../", dir + "/broken/f", link + "/../f", dir + "/none"}
	out, err := probeMany(t.Context(), pathTestHost(), nil, paths)
	require.NoError(t, err)
	records := strings.Split(out, probeRecordSep)
	require.Len(t, records, len(paths)+1)
	assert.True(t, strings.HasSuffix(records[0], "\nC:djEK\nR:"+base64.StdEncoding.EncodeToString([]byte(dir))+"\n"))
	assert.Equal(t, "absent\nR:"+base64.StdEncoding.EncodeToString([]byte(dir+"/x/y"))+"\n", records[1])
	for i, want := range []any{dir + "/f", dir + "/x/y/f", dir + "/sub", nil, link, nil, nil, nil, nil, filepath.Dir(dir) + "/f", dir + "/none"} {
		before := parseProbe(paths[i], records[i], nil)
		assert.Equal(t, paths[i], before["path"])
		assert.Equal(t, want, before["real_path"])
	}
	assert.Equal(t, "v1\n", parseProbe(paths[0], records[0], nil)["content"])
}

func TestParseProbePOSIXPath(t *testing.T) {
	const name = `/a/b\c`
	assert.Equal(t, name, parseProbe(name, "absent\nR:L2E=\n", nil)["real_path"])
	assert.NotContains(t, parseProbe(name, "absent\n", nil), "real_path")
}

func TestLinkProbe(t *testing.T) {
	for _, target := range []string{"-it's here", "a\nb\n", "-it's here\xff"} {
		name := t.TempDir() + "/current"
		require.NoError(t, os.Symlink(target, name))
		out, err := shellProbe(t.Context(), pathTestHost(), nil, name)
		require.NoError(t, err)
		assert.Contains(t, out, "\nL:"+base64.StdEncoding.EncodeToString([]byte(target))+"\nR:")
		before := parseProbe(name, out, nil)
		assert.Equal(t, "link", before["kind"])
		if strings.Contains(target, "\xff") {
			assert.NotContains(t, before, "link_target")
		} else {
			assert.Equal(t, target, before["link_target"])
		}
	}
	for _, suffix := range []string{"", "\nL:!", "\nL:"} {
		assert.NotContains(t, parseProbe("current", "link 777 u g 1 -"+suffix, nil), "link_target")
	}
}
