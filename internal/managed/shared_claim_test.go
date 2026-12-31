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
