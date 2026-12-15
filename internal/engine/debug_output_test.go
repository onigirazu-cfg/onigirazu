package engine

import (
	"bytes"
	"context"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The message of a debug task is printed directly, not through the logger
func TestDebugOutputMasksRegisteredSecret(t *testing.T) {
	const secret = `debug-output-fixture"\&value`
	logger.Redact(secret)
	for name, tc := range map[string]struct {
		msg  interface{}
		want string
	}{
		"text": {"value " + secret, "    value ***\n"},
		"list": {[]string{"value", secret}, "    [\"value\",\"***\"]\n"},
	} {
		t.Run(name, func(t *testing.T) {
			engine, _, _ := perHostEngine(t, types.TaskResult{
				Success: true, Output: map[string]interface{}{"msg": tc.msg},
			})
			var out bytes.Buffer
			engine.SetOutput(&out)
			host := twoHosts()[0]
			task := &types.Task{Name: "show", Module: "debug"}
			require.NoError(t, engine.executeTaskOnHost(context.Background(), task, &host, map[string]interface{}{}, &types.PlayResult{}))
			assert.Equal(t, tc.want, out.String())
		})
	}
}
