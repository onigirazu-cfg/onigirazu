package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useInventory sets the shared -i flag for one test
func useInventory(t *testing.T, paths ...string) {
	t.Helper()
	old := inventoryPaths
	inventoryPaths = paths
	t.Cleanup(func() { inventoryPaths = old })
}

func writeInventory(t *testing.T, dir, name, text string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

// `onigirazu inventory` merges all its -i sources; the later one wins
func TestInventoryCommandSeveralSources(t *testing.T) {
	dir := t.TempDir()
	useInventory(t,
		writeInventory(t, dir, "base.ini", "[web]\nweb1 role=base\nweb0\n"),
		writeInventory(t, dir, "site.yml", "all:\n  children:\n    web:\n      hosts:\n        web1: {role: site}\n        web2: {}\n"),
		"192.0.2.7,")

	oldList, oldJSON := inventoryList, inventoryJSON
	inventoryList, inventoryJSON = true, true
	t.Cleanup(func() { inventoryList, inventoryJSON = oldList, oldJSON })
	var out bytes.Buffer
	inventoryCmd.SetOut(&out)
	t.Cleanup(func() { inventoryCmd.SetOut(nil) })
	require.NoError(t, runInventory(inventoryCmd, nil))

	var got struct {
		Web struct {
			Hosts []string `json:"hosts"`
		} `json:"web"`
		Meta struct {
			Hostvars map[string]map[string]any `json:"hostvars"`
		} `json:"_meta"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &got), out.String())
	assert.ElementsMatch(t, []string{"web0", "web1", "web2"}, got.Web.Hosts)
	assert.Equal(t, "site", got.Meta.Hostvars["web1"]["role"])
	assert.Contains(t, out.String(), "192.0.2.7")
}

// without -i both commands look for an inventory file in the current directory
func TestInventorySourcesHere(t *testing.T) {
	t.Chdir(t.TempDir())
	useInventory(t)
	t.Setenv("ANSIBLE_INVENTORY", "")
	log := logger.NewWithWriter(false, io.Discard)
	writeInventory(t, ".", "inventory.yml", "all: {hosts: {web1: {}}}\n")
	got, err := inventorySourcesHere(log)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "inventory.yml", filepath.Base(got[0]))

	useInventory(t, "")
	again, err := inventorySourcesHere(log)
	require.NoError(t, err)
	assert.Equal(t, got, again)

	t.Setenv("ANSIBLE_INVENTORY", "a.ini, b.ini")
	got, err = inventorySourcesHere(log)
	require.NoError(t, err)
	assert.Equal(t, []string{"a.ini", "b.ini"}, got)
}

// neither command may hide the shared -i with a flag of its own
func TestInventoryFlagIsShared(t *testing.T) {
	NewRootCommand()
	for _, cmd := range []*cobra.Command{inventoryCmd, healthcheckCmd} {
		flag := cmd.InheritedFlags().Lookup("inventory")
		require.NotNil(t, flag, cmd.Name())
		assert.Equal(t, "stringArray", flag.Value.Type())
	}
}

// healthcheck still takes one host without a comma
func TestHealthcheckSingleHost(t *testing.T) {
	useInventory(t, "127.0.0.1")
	oldFormat, oldOutput, oldChecks := healthcheckFormat, healthcheckOutput, healthcheckChecks
	healthcheckFormat, healthcheckOutput, healthcheckChecks = "json", filepath.Join(t.TempDir(), "report.json"), "connectivity"
	t.Cleanup(func() { healthcheckFormat, healthcheckOutput, healthcheckChecks = oldFormat, oldOutput, oldChecks })
	require.NoError(t, runHealthcheck(healthcheckCmd, nil))
	assert.Equal(t, []string{"127.0.0.1"}, inventoryPaths)
}

// healthcheck reads host_vars next to every source
func TestHealthcheckReadsHostVars(t *testing.T) {
	dir := t.TempDir()
	useInventory(t,
		writeInventory(t, dir, "a/hosts.ini", "web1.invalid\n"),
		writeInventory(t, dir, "b/hosts.ini", "web2.invalid\n"))
	writeInventory(t, dir, "a/host_vars/web1.invalid.yml", "ansible_host: 127.0.0.1\n")
	writeInventory(t, dir, "b/host_vars/web2.invalid.yml", "ansible_host: 127.0.0.1\n")

	oldFormat, oldOutput, oldChecks := healthcheckFormat, healthcheckOutput, healthcheckChecks
	healthcheckFormat, healthcheckOutput, healthcheckChecks = "json", filepath.Join(dir, "report.json"), "connectivity"
	t.Cleanup(func() { healthcheckFormat, healthcheckOutput, healthcheckChecks = oldFormat, oldOutput, oldChecks })
	require.NoError(t, runHealthcheck(healthcheckCmd, nil))

	report, err := os.ReadFile(healthcheckOutput)
	require.NoError(t, err)
	assert.Contains(t, string(report), "web1.invalid")
	assert.Contains(t, string(report), "web2.invalid")
}
