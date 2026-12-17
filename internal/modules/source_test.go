package modules

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSourceVersion(t *testing.T) {
	const version = "1' *"
	s, err := verifyCheckScript(verifyCheck{kind: "package", args: map[string]interface{}{"name": "sample", "version": version}})
	require.NoError(t, err)
	require.Contains(t, s, vq(version)+"*")
}
