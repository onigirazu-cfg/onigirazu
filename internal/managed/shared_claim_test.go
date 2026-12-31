package managed

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreventDestroyOfOneTaskIsEnough(t *testing.T) {
	st := &State{}
	guarded, plain := fileRes("/a", "absent"), fileRes("/a", "file")
	guarded.PreventDestroy = true
	st.Update(run(true, []string{"p/a", "p/b"}, nil, task("p/a", guarded), task("p/b", plain)))
	assert.True(t, st.Find("h", "file", "/a").PreventDestroy)

	st.Update(run(true, []string{"p/b"}, nil, task("p/b", plain)))
	assert.False(t, st.Find("h", "file", "/a").PreventDestroy, "the task that asked for it left")
}

func TestAResourceSeenBeforeItsRollbackHasNoPreviousState(t *testing.T) {
	st := &State{}
	creator := task("p/a", fileRes("/a", "absent"))
	creator.RolledBack = true
	st.Update(run(true, []string{"p/a", "p/b"}, nil, creator, task("p/b", fileRes("/a", "file"))))
	r := st.Find("h", "file", "/a")
	require.NotNil(t, r)
	assert.Equal(t, OriginUnknown, r.Origin)
	assert.Equal(t, ActionForget, r.Action())
}

func TestFilesUnderACopiedDirectoryStay(t *testing.T) {
	st := &State{}
	st.Update(run(true, []string{"p/a", "p/b"}, nil, task("p/a", fileRes("/d/a", "absent")), task("p/b", fileRes("/e", "absent"))))
	tree := fileRes("/d/", "directory")
	tree.Tree = true
	orphans := st.Update(run(true, []string{"p/t"}, nil, task("p/t", tree)))
	require.Len(t, orphans, 1)
	assert.Equal(t, "/e", orphans[0].ID)
}

func TestAnEarlierClaimKeepsItsStateWhenALaterChangeIsUndone(t *testing.T) {
	st := &State{}
	later := task("p/b", fileRes("/a", "file"))
	later.RolledBack = true
	st.Update(run(true, []string{"p/a", "p/b"}, nil, task("p/a", fileRes("/a", "absent")), later))
	assert.Equal(t, OriginCreated, st.Find("h", "file", "/a").Origin)
}

func TestFileClaimReplacesTheDirectoryOfOlderVersions(t *testing.T) {
	copied := task("p/a", fileRes("/d/f", "file"))
	copied.Module = "copy"
	for _, old := range []string{"/d", "/d/"} {
		st := &State{}
		st.Update(run(true, []string{"p/a"}, nil, task("p/a", fileRes(old, "directory"))))
		assert.Empty(t, st.Update(run(true, []string{"p/a"}, nil, copied)))
		assert.Nil(t, st.Find("h", "file", old))
		require.NotNil(t, st.Find("h", "file", "/d/f"))
	}

	// a task of another module that managed the directory itself
	st := &State{}
	st.Update(run(true, []string{"p/a"}, nil, task("p/a", fileRes("/d", "directory"))))
	touched := task("p/a", fileRes("/d/f", "file"))
	touched.Module = "file"
	assert.Len(t, st.Update(run(true, []string{"p/a"}, nil, touched)), 1)

	// another task still claims the directory
	st = &State{}
	st.Update(run(true, []string{"p/a", "p/d"}, nil, task("p/a", fileRes("/d", "directory")), task("p/d", fileRes("/d", "directory"))))
	st.Update(run(true, []string{"p/a", "p/d"}, nil, copied, task("p/d", fileRes("/d", "directory"))))
	assert.NotNil(t, st.Find("h", "file", "/d"))
}

func TestFilesUnderARelativeCopiedDirectoryStay(t *testing.T) {
	st := &State{}
	st.Update(run(true, []string{"p/a"}, nil, task("p/a", fileRes("app.conf", "absent"))))
	tree := fileRes("./", "directory")
	tree.Tree = true
	assert.Empty(t, st.Update(run(true, []string{"p/t"}, nil, task("p/t", tree))))
}
