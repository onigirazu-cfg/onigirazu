package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRenderOnceListen(t *testing.T) {
	dir := t.TempDir()
	pb, inv, dest := filepath.Join(dir, "site.yml"), filepath.Join(dir, "hosts.yml"), filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(inv, []byte("all:\n  hosts:\n    example.com:\n      ansible_connection: local\n"), 0600))
	require.NoError(t, os.WriteFile(pb, []byte(`- hosts: all
  gather_facts: false
  tasks:
    - copy:
        dest: `+dest+`
        content: "{{ onigirazu_host }}|{{ message }}"
`), 0600))
	t.Run("serve", func(t *testing.T) {
		server, err := newServer(&ServeConfig{DataDir: t.TempDir(), Retain: 5}, io.Discard)
		require.NoError(t, err)
		const value = "{{ 6 * 7 }}"
		job := &ServeJob{Name: "sample", Kind: "apply", Playbook: pb, Inventory: inv, ExtraVars: map[string]string{"ansible_host": value, "message": value}}
		_, err = server.execute(context.Background(), job, "")
		require.NoError(t, err)
		got, err := os.ReadFile(dest)
		require.NoError(t, err)
		require.Equal(t, value+"|"+value, string(got))
	})
	cfg := &ListenConfig{Rules: []ListenRule{{Source: "events", Name: "sample", Playbook: pb, Inventory: inv, ExtraVars: map[string]string{"ansible_host": "{{ event.address }}", "message": "{{ event.text }}"}}}}
	d := newDispatcher(cfg, runListenJob)
	for _, value := range []string{"{{6*7}}", "{{ 6 * 7 }}"} {
		t.Run(value, func(t *testing.T) {
			jobs, err := d.match("events", map[string]interface{}{"address": value, "text": value}, nil)
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			_, failed, err := runListenJob(jobs[0])
			require.NoError(t, err)
			require.Zero(t, failed)
			got, err := os.ReadFile(dest)
			require.NoError(t, err)
			require.Equal(t, value+"|"+value, string(got))
		})
	}
}
