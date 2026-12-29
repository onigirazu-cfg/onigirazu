package inventory

import (
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/stretchr/testify/require"
)

// group_vars files win over the variables of every group in the inventory.
func TestGroupVarsFilesOverInlineVariables(t *testing.T) {
	const inline = `all:
  vars: {only_inline: all}
  children:
    parent:
      vars: {from_parent: inline}
      children:
        child:
          hosts: {app: {own: host}}
          vars: {everywhere: inline, from_parent: child, only_inline: child, own: inline, ansible_user: inline, ansible_password: inline}
`
	for _, ext := range []string{"yml", "ini"} {
		t.Run(ext, func(t *testing.T) {
			dir := t.TempDir()
			text := inline
			if ext == "ini" {
				text = "[child]\napp own=host\n[parent:children]\nchild\n[all:vars]\nonly_inline=all\n[parent:vars]\nfrom_parent=inline\n[child:vars]\neverywhere=inline\nfrom_parent=child\nonly_inline=child\nown=inline\nansible_user=inline\nansible_password=inline\n"
			}
			writeFiles(t, dir, map[string]string{
				"hosts." + ext:          text,
				"group_vars/all.yml":    "everywhere: all file\nfrom_parent: all file\nown: all file\nansible_user: file\nansible_password: file\n",
				"group_vars/parent.yml": "from_parent: parent file\n",
				"host_vars/app.yml":     "from_host_vars: yes\n",
			})
			p := parser.NewEnhancedParser(nil, &mockLogger{})
			loader := NewMultiSourceLoader(p, &mockLogger{}, nil, 0).TrackSources()
			inv, err := loader.LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "hosts."+ext)})
			require.NoError(t, err)
			entries, err := EffectiveProvenance(inv, "app", loader.Sources())
			require.NoError(t, err)
			files := map[string]string{}
			for _, entry := range entries {
				files[entry.Name] = filepath.Base(entry.Source)
			}
			require.Equal(t, "all.yml", files["everywhere"])
			require.Equal(t, "parent.yml", files["from_parent"])
			require.Equal(t, "hosts."+ext, files["only_inline"])
			m := setupTestManager(t)
			require.NoError(t, m.SetInventory(inv))
			for _, pattern := range []string{"all", "parent", "child", "app"} {
				hosts, err := m.GetHosts(pattern)
				require.NoError(t, err)
				require.Len(t, hosts, 1)
				vars := hosts[0].Vars
				require.Equal(t, []any{"all file", "parent file", "child", "host"}, []any{vars["everywhere"], vars["from_parent"], vars["only_inline"], vars["own"]}, pattern)
				require.Equal(t, []string{"file", "file"}, []string{hosts[0].User, hosts[0].Password}, pattern)
			}
		})
	}
}
