package inventory

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/stretchr/testify/require"
)

type varsLog struct {
	*logger.Logger
	mu       sync.Mutex
	warnings []string
}

func (l *varsLog) Warn(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func loadVarsTree(t *testing.T, files map[string]string, sources ...string) (*Manager, *varsLog) {
	t.Helper()
	dir, log := t.TempDir(), &varsLog{Logger: logger.New(false)}
	for name, text := range files {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
	}
	paths := make([]string, 0, len(sources))
	for _, s := range sources {
		paths = append(paths, filepath.Join(dir, s))
	}
	p := parser.NewEnhancedParser(nil, log)
	loader := NewMultiSourceLoader(p, log, nil, 0)
	loader.AddVarsDir(filepath.Join(dir, "play"))
	inv, err := loader.LoadFromMultipleSources(t.Context(), paths)
	require.NoError(t, err)
	m := NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	return m, log
}

func TestVarsFileForms(t *testing.T) {
	m, log := loadVarsTree(t, map[string]string{
		"a.ini":                        "[web]\ndb.example.com\napp\n",
		"host_vars/db.example.com":     "named: true\n",
		"host_vars/README.md":          "# not: [variables\n",
		"host_vars/app/b.yml":          "x: b\nlast: b\n",
		"host_vars/app/a/deep.yml":     "x: deep\ndeep: true\n",
		"host_vars/app/c.yml~":         "x: backup\n",
		"host_vars/app/skip.d/one.yml": "x: skipped\n",
		"host_vars/app.yml":            "ignored: true\n",
		"group_vars/web.yml":           "first: true\n",
		"group_vars/web.yaml":          "second: true\n",
	}, "a.ini")
	vars, _ := m.AnsibleHostVars("db.example.com")
	require.Equal(t, true, vars["named"])
	require.Equal(t, true, vars["first"])
	require.NotContains(t, vars, "second")
	vars, _ = m.AnsibleHostVars("app")
	require.Equal(t, []any{"b", "b", true}, []any{vars["x"], vars["last"], vars["deep"]})
	require.NotContains(t, vars, "ignored")
	require.Len(t, log.warnings, 2) // a file that is not read is named
}

func TestVarsFilesOfAnotherSourcesHost(t *testing.T) {
	// the name is known only from the second source
	m, _ := loadVarsTree(t, map[string]string{
		"a.ini": "app\n", "host_vars/db.example.com": "x: 1\n", "other/b.ini": "db.example.com\n",
	}, "a.ini", "other/b.ini")
	vars, _ := m.AnsibleHostVars("db.example.com")
	require.Equal(t, 1, vars["x"])
}

func TestVarsDirIsALink(t *testing.T) {
	shared := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(shared, "one.yml"), []byte("x: linked\n"), 0o600))
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "group_vars"), 0o700))
	require.NoError(t, os.Symlink(shared, filepath.Join(dir, "group_vars", "web")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.ini"), []byte("[web]\napp\n"), 0o600))
	log := logger.New(false)
	p := parser.NewEnhancedParser(nil, log)
	inv, err := NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "a.ini")})
	require.NoError(t, err)
	require.Equal(t, "linked", inv.Groups["web"].Vars["x"])
}

func TestPlaybookGroupVarsWinOverInventoryOnes(t *testing.T) {
	m, _ := loadVarsTree(t, map[string]string{
		"a.ini":                    "[web]\napp\n[site:children]\nweb\n",
		"group_vars/web.yml":       "x: child\ny: child\nz: child\n",
		"play/group_vars/site.yml": "x: parent\n",
		"play/group_vars/all.yml":  "y: all\n",
	}, "a.ini")
	vars, _ := m.AnsibleHostVars("app")
	require.Equal(t, []any{"parent", "child", "child"}, []any{vars["x"], vars["y"], vars["z"]})
}

func TestVarsDirLinkLoop(t *testing.T) {
	dir := t.TempDir()
	web := filepath.Join(dir, "group_vars", "web")
	require.NoError(t, os.MkdirAll(filepath.Join(web, "sub"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(web, "sub", "one.yml"), []byte("x: 1\n"), 0o600))
	require.NoError(t, os.Symlink(".", filepath.Join(web, "sub", "loop")))
	require.NoError(t, os.Symlink("..", filepath.Join(web, "sub", "up")))
	require.NoError(t, os.Symlink("gone", filepath.Join(web, "sub", "broken.d")))
	files, err := varsFilesIn(web, nil)
	require.NoError(t, err)
	require.Len(t, files, 1)
}

func TestVarsFileOfAHostInAGroupOnly(t *testing.T) {
	m, _ := loadVarsTree(t, map[string]string{
		"a.yml":                       "groups:\n  web:\n    hosts:\n      db.example.com: {address: 192.0.2.1}\n",
		"host_vars/db.example.com":    "x: 1\n",
		"group_vars/web~":             "not: [variables\n",
		"group_vars/stage.prod/a.yml": "y: 1\n",
	}, "a.yml")
	vars, _ := m.AnsibleHostVars("db.example.com")
	require.Equal(t, 1, vars["x"])
	require.Contains(t, m.inventory.Groups, "stage.prod") // for group_by
	require.NotContains(t, m.inventory.Groups, "web~")
}
