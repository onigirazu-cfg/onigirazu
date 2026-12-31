package modules

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPauseModuleCreation(t *testing.T) {
	m := &PauseModule{BaseModule: NewBaseModule("pause")}
	assert.NotNil(t, m)
	assert.Equal(t, "pause", m.name)
}

func TestPauseModuleDescription(t *testing.T) {
	m := &PauseModule{BaseModule: NewBaseModule("pause")}
	desc := m.GetDescription()
	assert.NotEmpty(t, desc)
}

func TestPausePromptMasksRegisteredSecret(t *testing.T) {
	const secret = "pause-prompt-fixture"
	logger.Redact(secret)
	var out bytes.Buffer
	_, err := NewPauseModule().Execute(WithOutput(context.Background(), &out), types.Host{Name: "h"},
		map[string]interface{}{"prompt": "use " + secret})
	require.NoError(t, err)
	assert.Equal(t, "use ***\n", out.String())

	// a newline that ends the secret goes with it; the prompt still ends its line
	const block = "pause-block-fixture\n"
	logger.Redact(block)
	out.Reset()
	_, err = NewPauseModule().Execute(WithOutput(context.Background(), &out), types.Host{Name: "h"},
		map[string]interface{}{"prompt": "use " + block})
	require.NoError(t, err)
	assert.Equal(t, "use ***\n", out.String())
}

func TestPromptAfterATimedOutOneGetsItsAnswer(t *testing.T) {
	in, out := io.Pipe()
	p := newPromptReader(in)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, _, err := p.line(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	go func() {
		_, _ = io.WriteString(out, "one\ntwo\n")
		_ = out.Close()
	}()
	for _, want := range []string{"one", "two"} {
		text, ok, err := p.line(t.Context())
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, want, text)
	}
	_, ok, err := p.line(t.Context())
	require.NoError(t, err)
	assert.False(t, ok, "end of the input")
}
