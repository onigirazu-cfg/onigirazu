package cli

import (
	"context"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/rollback"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestRollbackTemplates(t *testing.T) {
	tmpl := rollbackTemplates(func(provider, item, field string) (string, error) { return provider, nil })
	defer tmpl.Close()
	got, err := tmpl.Render(t.Context(), `{{ vault('item', 'field') }} {{ bitwarden('item') }}`, nil)
	require.NoError(t, err)
	require.Equal(t, "vault bitwarden", got)
}

func TestUndoAfterCancel(t *testing.T) {
	inv, err := loadInventoryFrom(t.Context(), logger.New(false), []string{"example.com,"})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	resolve := undoHosts(ctx, inv, func(ctx context.Context, h types.Host, saved rollback.ResourceSnapshot) (types.Host, error) {
		return h, ctx.Err()
	})
	h, err := resolve(rollback.ResourceSnapshot{Host: "example.com", Connection: "ssh"})
	require.NoError(t, err)
	require.Equal(t, "example.com", h.Name)
}
