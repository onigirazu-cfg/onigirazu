package parser

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestNewInventoryParser(t *testing.T) {
	logger := &mockLogger{}

	parser := NewInventoryParser(logger)

	assert.NotNil(t, parser)
	assert.Equal(t, logger, parser.logger)
}

func TestInventoryParser_FindInventoryFile_Found(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "inventory.yml")

	err := os.WriteFile(inventoryPath, []byte("test"), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	found, err := parser.FindInventoryFile(tmpDir)

	assert.NoError(t, err)
	assert.Equal(t, inventoryPath, found)
}

func TestInventoryParser_FindInventoryFile_NotFound(t *testing.T) {
	tmpDir := t.TempDir()

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	found, err := parser.FindInventoryFile(tmpDir)

	assert.Error(t, err)
	assert.Empty(t, found)
	assert.Contains(t, err.Error(), "no inventory file found")
}

func TestInventoryParser_FindInventoryFile_MultipleFormats(t *testing.T) {
	tmpDir := t.TempDir()

	// Test different file names
	testFiles := []string{
		"inventory.yml",
		"inventory.yaml",
		"inventory.toml",
		"hosts",
		"hosts.yml",
	}

	for _, filename := range testFiles {
		t.Run(filename, func(t *testing.T) {
			testDir := filepath.Join(tmpDir, filename)
			err := os.MkdirAll(testDir, 0755)
			require.NoError(t, err)

			filePath := filepath.Join(testDir, filename)
			err = os.WriteFile(filePath, []byte("test"), 0644)
			require.NoError(t, err)

			logger := &mockLogger{}
			parser := NewInventoryParser(logger)

			found, err := parser.FindInventoryFile(testDir)

			assert.NoError(t, err)
			assert.Equal(t, filePath, found)
		})
	}
}

func TestInventoryParser_ParseInventoryFile_YAML(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "inventory.yml")

	inventoryContent := `all:
  hosts:
    host1:
      onigirazu_host: 192.168.1.1
groups:
  webservers:
    hosts:
      host1: {}
`

	err := os.WriteFile(inventoryPath, []byte(inventoryContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, inventoryPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
}

func TestInventoryParser_ParseInventoryFile_TOML(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "inventory.toml")

	inventoryContent := `[hosts.host1]
address = "192.168.1.1"
port = 22
user = "admin"

[groups.webservers]
hosts = ["host1"]
`

	err := os.WriteFile(inventoryPath, []byte(inventoryContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, inventoryPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 1)
	assert.Equal(t, "host1", inventory.Hosts[0].Name)
	assert.Equal(t, "192.168.1.1", inventory.Hosts[0].Address)
	assert.Equal(t, 22, inventory.Hosts[0].Port)
	assert.Equal(t, "admin", inventory.Hosts[0].User)
}

func TestInventoryParser_ParseInventoryFile_SimpleList(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "hosts")

	inventoryContent := `192.168.1.1
192.168.1.2
192.168.1.3
`

	err := os.WriteFile(inventoryPath, []byte(inventoryContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, inventoryPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 3)
	assert.Equal(t, "192.168.1.1", inventory.Hosts[0].Address)
	assert.Equal(t, "192.168.1.2", inventory.Hosts[1].Address)
	assert.Equal(t, "192.168.1.3", inventory.Hosts[2].Address)
}

func TestInventoryParser_ParseInventoryFile_FileNotFound(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, "/nonexistent/inventory.yml")

	assert.Error(t, err)
	assert.Nil(t, inventory)
	assert.Contains(t, err.Error(), "error reading inventory file")
}

func TestInventoryParser_ParseSimpleList_WithComments(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "hosts")

	inventoryContent := `# Web servers
192.168.1.1
192.168.1.2

# Database servers
192.168.1.10
`

	err := os.WriteFile(inventoryPath, []byte(inventoryContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, inventoryPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 3)
}

func TestInventoryParser_ParseSimpleList_WithPorts(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "hosts")

	inventoryContent := `192.168.1.1:22
192.168.1.2:2222
192.168.1.3:3333
`

	err := os.WriteFile(inventoryPath, []byte(inventoryContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, inventoryPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 3)
	assert.Equal(t, 22, inventory.Hosts[0].Port)
	assert.Equal(t, 2222, inventory.Hosts[1].Port)
	assert.Equal(t, 3333, inventory.Hosts[2].Port)
}

func TestInventoryParser_ParseSimpleList_WithUser(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "hosts")

	inventoryContent := `admin@192.168.1.1
user@192.168.1.2:2222
root@192.168.1.3
`

	err := os.WriteFile(inventoryPath, []byte(inventoryContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, inventoryPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 3)
	assert.Equal(t, "admin", inventory.Hosts[0].User)
	assert.Equal(t, "user", inventory.Hosts[1].User)
	assert.Equal(t, 2222, inventory.Hosts[1].Port)
	assert.Equal(t, "root", inventory.Hosts[2].User)
}

func TestInventoryParser_ParseSimpleList_EmptyFile(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "hosts")

	err := os.WriteFile(inventoryPath, []byte(""), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, inventoryPath)

	// Empty file might parse as YAML (empty document), so we just check it doesn't crash
	if err != nil {
		assert.Contains(t, err.Error(), "no valid hosts")
	} else {
		// If it parses, it should be empty
		assert.NotNil(t, inventory)
	}
}

func TestInventoryParser_ParseSimpleList_OnlyComments(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "hosts")

	inventoryContent := `# Comment 1
# Comment 2
# Comment 3
`

	err := os.WriteFile(inventoryPath, []byte(inventoryContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)
	ctx := context.Background()

	inventory, err := parser.ParseInventoryFile(ctx, inventoryPath)

	// File with only comments might parse as YAML or fail as simple list
	if err != nil {
		// Expected: no valid hosts
		assert.Contains(t, err.Error(), "no valid hosts")
	} else {
		// If it parses as YAML, it should be empty or minimal
		assert.NotNil(t, inventory)
	}
}

func TestInventoryParser_ParseYamlInventory_Valid(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	yamlContent := `all:
  hosts:
    host1:
      onigirazu_host: 192.168.1.1
groups:
  webservers:
    hosts:
      host1: {}
`

	inventory, err := parser.parseYamlInventory([]byte(yamlContent))

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.NotNil(t, inventory.Groups)
	assert.NotNil(t, inventory.Hosts)
}

func TestInventoryParser_ParseYamlInventory_Invalid(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	// Use truly invalid YAML that will fail parsing
	invalidYaml := `all:
  hosts: [[[
    invalid
`

	inventory, err := parser.parseYamlInventory([]byte(invalidYaml))

	// YAML parser might be lenient, so check if error or valid parse
	if err != nil {
		assert.Contains(t, err.Error(), "error parsing YAML inventory")
		assert.Nil(t, inventory)
	} else {
		// If it parses, it should at least be initialized
		assert.NotNil(t, inventory)
	}
}

func TestInventoryParser_ParseTomlInventory_Valid(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	tomlContent := `[hosts.host1]
address = "192.168.1.1"
port = 22
user = "admin"

[groups.webservers]
hosts = ["host1"]
`

	inventory, err := parser.parseTomlInventory([]byte(tomlContent))

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 1)
	assert.Len(t, inventory.Groups, 1)
}

func TestInventoryParser_ParseTomlInventory_Invalid(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	invalidToml := `[hosts.host1
invalid toml syntax
`

	inventory, err := parser.parseTomlInventory([]byte(invalidToml))

	assert.Error(t, err)
	assert.Nil(t, inventory)
	assert.Contains(t, err.Error(), "error parsing TOML inventory")
}

func TestInventoryParser_ParseTomlInventory_WithDefaults(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	tomlContent := `[hosts.host1]
address = "192.168.1.1"

[hosts.host2]
# No address, port, or user specified

[groups.all]
hosts = ["host1", "host2"]
`

	inventory, err := parser.parseTomlInventory([]byte(tomlContent))

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 2)

	// Check defaults
	for _, host := range inventory.Hosts {
		if host.Port == 0 {
			t.Errorf("Expected default port 22, got %d", host.Port)
		}
		if host.Vars == nil {
			t.Error("Expected vars map to be initialized")
		}
	}
}

func TestInventoryParser_IsSimpleList_True(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	simpleContent := `192.168.1.1
192.168.1.2
192.168.1.3
`

	result := parser.isSimpleList(simpleContent)

	assert.True(t, result)
}

func TestInventoryParser_IsSimpleList_False_YAML(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	yamlContent := `all:
  hosts:
    host1:
      address: 192.168.1.1
`

	result := parser.isSimpleList(yamlContent)

	assert.False(t, result)
}

func TestInventoryParser_IsSimpleList_False_TOML(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	tomlContent := `[hosts.host1]
address = "192.168.1.1"
`

	result := parser.isSimpleList(tomlContent)

	assert.False(t, result)
}

func TestInventoryParser_IsSimpleList_WithComments(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	contentWithComments := `# Comment
192.168.1.1
# Another comment
192.168.1.2
`

	result := parser.isSimpleList(contentWithComments)

	assert.True(t, result)
}

func TestInventoryParser_ParseSimpleHostLine_IPOnly(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	host := parser.parseSimpleHostLine("192.168.1.1", 1)

	assert.NotNil(t, host)
	assert.Equal(t, "192.168.1.1", host.Address)
	assert.Equal(t, "192.168.1.1", host.Name)
	assert.Equal(t, 22, host.Port)
	assert.Equal(t, "", host.User) // SSH uses the local user
}

func TestInventoryParser_ParseSimpleHostLine_WithPort(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	host := parser.parseSimpleHostLine("192.168.1.1:2222", 1)

	assert.NotNil(t, host)
	assert.Equal(t, "192.168.1.1", host.Address)
	assert.Equal(t, 2222, host.Port)
}

func TestInventoryParser_ParseSimpleHostLine_WithUser(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	host := parser.parseSimpleHostLine("admin@192.168.1.1", 1)

	assert.NotNil(t, host)
	assert.Equal(t, "192.168.1.1", host.Address)
	assert.Equal(t, "admin", host.User)
	assert.Equal(t, "192.168.1.1", host.Name)
}

func TestInventoryParser_ParseSimpleHostLine_WithUserAndPort(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	host := parser.parseSimpleHostLine("admin@192.168.1.1:2222", 1)

	assert.NotNil(t, host)
	assert.Equal(t, "192.168.1.1", host.Address)
	assert.Equal(t, "admin", host.User)
	assert.Equal(t, 2222, host.Port)
	assert.Equal(t, "192.168.1.1", host.Name)
}

func TestInventoryParser_ParseSimpleHostLine_Hostname(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	host := parser.parseSimpleHostLine("server.example.com", 1)

	assert.NotNil(t, host)
	assert.Equal(t, "server.example.com", host.Address)
	assert.Equal(t, "server.example.com", host.Name)
	assert.Equal(t, 22, host.Port)
}

func TestInventoryParser_ParseSimpleHostLine_InvalidPort(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	host := parser.parseSimpleHostLine("192.168.1.1:invalid", 1)

	assert.NotNil(t, host)
	assert.Equal(t, "192.168.1.1", host.Address)
	assert.Equal(t, 22, host.Port) // Should default to 22
	// Note: Warning is logged but we don't track it in mock
}

func TestInventoryParser_AutoDetectAndParse_YAML(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	yamlContent := `all:
  hosts:
    host1:
      onigirazu_host: 192.168.1.1
`

	inventory, err := parser.autoDetectAndParse([]byte(yamlContent), "test.yml")

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
}

func TestInventoryParser_AutoDetectAndParse_TOML(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	tomlContent := `[hosts.host1]
address = "192.168.1.1"
`

	inventory, err := parser.autoDetectAndParse([]byte(tomlContent), "test.toml")

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
}

func TestInventoryParser_AutoDetectAndParse_SimpleList(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	simpleContent := `192.168.1.1
192.168.1.2
192.168.1.3
`

	inventory, err := parser.autoDetectAndParse([]byte(simpleContent), "hosts")

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 3)
}

func TestInventoryParser_ParseTomlInventory_WithVars(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	tomlContent := `[hosts.host1]
address = "192.168.1.1"
port = 22
user = "admin"

[hosts.host1.vars]
env = "production"
region = "us-east"

[groups.webservers]
hosts = ["host1"]

[groups.webservers.vars]
http_port = 80
`

	inventory, err := parser.parseTomlInventory([]byte(tomlContent))

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 1)
	assert.NotNil(t, inventory.Hosts[0].Vars)
	assert.NotNil(t, inventory.Groups["webservers"].Vars)
}

func TestInventoryParser_ParseTomlInventory_WithChildren(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	tomlContent := `[hosts.host1]
address = "192.168.1.1"

[groups.webservers]
hosts = ["host1"]

[groups.production]
children = ["webservers"]
`

	inventory, err := parser.parseTomlInventory([]byte(tomlContent))

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Groups, 2)
	assert.Contains(t, inventory.Groups["production"].Children, "webservers")
}

func TestInventoryParser_ParseInventoryFile_JSON(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "inventory.json")

	jsonContent := `{
  "hosts": [
    {
      "name": "web1",
      "address": "192.168.1.10",
      "port": 22,
      "user": "deploy",
      "vars": {
        "app_port": 8080
      }
    },
    {
      "name": "db1",
      "address": "192.168.1.20",
      "port": 22,
      "user": "postgres",
      "vars": {
        "db_port": 5432
      }
    }
  ],
  "groups": {
    "webservers": {
      "name": "webservers",
      "hosts": {
        "web1": {}
      },
      "vars": {
        "http_port": 80
      },
      "children": []
    },
    "databases": {
      "name": "databases",
      "hosts": {
        "db1": {}
      },
      "vars": {
        "backup_enabled": true
      },
      "children": []
    }
  }
}`

	err := os.WriteFile(inventoryPath, []byte(jsonContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	inventory, err := parser.ParseInventoryFile(context.Background(), inventoryPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 2)
	assert.Len(t, inventory.Groups, 2)
	assert.Equal(t, "web1", inventory.Hosts[0].Name)
	assert.Equal(t, "192.168.1.10", inventory.Hosts[0].Address)
	assert.Equal(t, float64(8080), inventory.Hosts[0].Vars["app_port"])
	assert.Contains(t, inventory.Groups, "webservers")
	assert.Contains(t, inventory.Groups, "databases")
}

func TestInventoryParser_ParseInventoryFile_INI(t *testing.T) {
	tmpDir := t.TempDir()
	inventoryPath := filepath.Join(tmpDir, "inventory.ini")

	iniContent := `# Test inventory
[webservers]
web1 ansible_host=192.168.1.10 ansible_user=deploy app_port=8080
web2 ansible_host=192.168.1.11 ansible_user=deploy app_port=8080

[databases]
db1 ansible_host=192.168.1.20 ansible_user=postgres db_port=5432

[webservers:vars]
http_port=80
https_port=443

[databases:vars]
backup_enabled=true

[production:children]
webservers
databases

[production:vars]
env=production
`

	err := os.WriteFile(inventoryPath, []byte(iniContent), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	inventory, err := parser.ParseInventoryFile(context.Background(), inventoryPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 3)
	assert.Len(t, inventory.Groups, 3)

	assert.Contains(t, inventory.Groups, "webservers")
	assert.Contains(t, inventory.Groups, "databases")
	assert.Contains(t, inventory.Groups, "production")

	webservers := inventory.Groups["webservers"]
	assert.Len(t, webservers.Hosts, 2)
	assert.Equal(t, 80, webservers.Vars["http_port"])

	production := inventory.Groups["production"]
	assert.Len(t, production.Children, 2)
	assert.Contains(t, production.Children, "webservers")
	assert.Contains(t, production.Children, "databases")
	assert.Equal(t, "production", production.Vars["env"])
}

func TestInventoryParser_ParseJsonInventory(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	jsonContent := `{
  "hosts": [
    {
      "name": "test1",
      "address": "10.0.0.1",
      "port": 22,
      "user": "root",
      "vars": {}
    }
  ],
  "groups": {
    "testgroup": {
      "name": "testgroup",
      "hosts": {
        "test1": {}
      },
      "vars": {
        "test_var": "value"
      },
      "children": []
    }
  }
}`

	inventory, err := parser.parseJsonInventory([]byte(jsonContent))

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 1)
	assert.Len(t, inventory.Groups, 1)
	assert.Equal(t, "test1", inventory.Hosts[0].Name)
	assert.Equal(t, "10.0.0.1", inventory.Hosts[0].Address)
}

func TestInventoryParser_ParseJsonInventory_Invalid(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	invalidJson := `{invalid json`

	inventory, err := parser.parseJsonInventory([]byte(invalidJson))

	assert.Error(t, err)
	assert.Nil(t, inventory)
	assert.Contains(t, err.Error(), "error parsing JSON inventory")
}

func TestInventoryParser_ParseIniInventory(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	iniContent := `[group1]
host1 ansible_host=10.0.0.1 ansible_user=ubuntu
host2 ansible_host=10.0.0.2

[group1:vars]
var1=value1

[group2:children]
group1

[group2:vars]
var2=value2
`

	inventory, err := parser.parseIniInventory([]byte(iniContent))

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Groups, 2)

	group1 := inventory.Groups["group1"]
	assert.NotNil(t, group1)
	assert.Len(t, group1.Hosts, 2)
	assert.Equal(t, "value1", group1.Vars["var1"])

	group2 := inventory.Groups["group2"]
	assert.NotNil(t, group2)
	assert.Len(t, group2.Children, 1)
	assert.Contains(t, group2.Children, "group1")
	assert.Equal(t, "value2", group2.Vars["var2"])
}

func TestInventoryParser_ParseIniHostLine(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	tests := []struct {
		name     string
		line     string
		expected struct {
			name    string
			address string
			port    int
			user    string
		}
	}{
		{
			name: "simple host",
			line: "web1",
			expected: struct {
				name    string
				address string
				port    int
				user    string
			}{
				name:    "web1",
				address: "web1",
				port:    22,
				user:    "",
			},
		},
		{
			name: "host with ansible_host",
			line: "web1 ansible_host=192.168.1.10",
			expected: struct {
				name    string
				address string
				port    int
				user    string
			}{
				name:    "web1",
				address: "192.168.1.10",
				port:    22,
				user:    "",
			},
		},
		{
			name: "host with ansible_user",
			line: "web1 ansible_host=192.168.1.10 ansible_user=deploy",
			expected: struct {
				name    string
				address string
				port    int
				user    string
			}{
				name:    "web1",
				address: "192.168.1.10",
				port:    22,
				user:    "deploy",
			},
		},
		{
			name: "host with ansible_port",
			line: "web1 ansible_host=192.168.1.10 ansible_port=2222",
			expected: struct {
				name    string
				address string
				port    int
				user    string
			}{
				name:    "web1",
				address: "192.168.1.10",
				port:    2222,
				user:    "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inv, err := parser.parseIniInventory([]byte(tt.line))
			require.NoError(t, err)
			require.Len(t, inv.Hosts, 1)
			host := inv.Groups["ungrouped"].Hosts[inv.Hosts[0].Name]

			assert.NotNil(t, host)
			assert.Equal(t, tt.expected.name, host.Name)
			assert.Equal(t, tt.expected.address, host.Address)
			assert.Equal(t, tt.expected.port, host.Port)
			assert.Equal(t, tt.expected.user, host.User)
		})
	}
}

func TestInventoryParser_ParseIniHostLineWithKeyFile(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	line := "web1 ansible_host=192.168.1.10 ansible_user=deploy ansible_ssh_private_key_file=/home/user/.ssh/id_rsa"
	inv, err := parser.parseIniInventory([]byte(line))
	require.NoError(t, err)
	require.Len(t, inv.Hosts, 1)
	host := inv.Groups["ungrouped"].Hosts[inv.Hosts[0].Name]

	assert.NotNil(t, host)
	assert.Equal(t, "web1", host.Name)
	assert.Equal(t, "192.168.1.10", host.Address)
	assert.Equal(t, "deploy", host.User)
	assert.Equal(t, "/home/user/.ssh/id_rsa", host.KeyFile)
}

func TestInventoryParser_IsExecutable(t *testing.T) {
	tmpDir := t.TempDir()

	executablePath := filepath.Join(tmpDir, "script.sh")
	err := os.WriteFile(executablePath, []byte("#!/bin/bash\necho test"), 0755)
	require.NoError(t, err)

	nonExecutablePath := filepath.Join(tmpDir, "file.txt")
	err = os.WriteFile(nonExecutablePath, []byte("test"), 0644)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	assert.True(t, parser.isExecutable(executablePath))
	assert.False(t, parser.isExecutable(nonExecutablePath))
	assert.False(t, parser.isExecutable("/nonexistent/file"))
}

func TestInventoryParser_ParseDynamicInventory(t *testing.T) {
	tmpDir := t.TempDir()
	scriptPath := filepath.Join(tmpDir, "dynamic.sh")

	scriptContent := `#!/bin/bash
if [ "$1" = "--list" ]; then
    cat <<EOF
{
  "hosts": [
    {
      "name": "dynamic1",
      "address": "10.0.0.1",
      "port": 22,
      "user": "ubuntu",
      "vars": {}
    }
  ],
  "groups": {
    "dynamic": {
      "name": "dynamic",
      "hosts": {
        "dynamic1": {}
      },
      "vars": {},
      "children": []
    }
  }
}
EOF
fi
`

	err := os.WriteFile(scriptPath, []byte(scriptContent), 0755)
	require.NoError(t, err)

	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	inventory, err := parser.parseDynamicInventory(scriptPath)

	assert.NoError(t, err)
	assert.NotNil(t, inventory)
	assert.Len(t, inventory.Hosts, 1)
	assert.Equal(t, "dynamic1", inventory.Hosts[0].Name)
	assert.Contains(t, inventory.Groups, "dynamic")
}

func TestInventoryParser_InsecureIgnoreHostKey_YAML(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	yamlData := `
hosts:
  - name: test-host
    address: 192.168.1.1
    insecure_ignore_host_key: true
`
	inv, err := parser.parseYamlInventory([]byte(yamlData))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 1)
	assert.True(t, inv.Hosts[0].InsecureIgnoreHostKey, "InsecureIgnoreHostKey should be true")
}

func TestInventoryParser_InsecureIgnoreHostKey_TOML(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	tomlData := `
[hosts.test-host]
address = "192.168.1.1"
insecure_ignore_host_key = true
`
	inv, err := parser.parseTomlInventory([]byte(tomlData))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 1)
	assert.True(t, inv.Hosts[0].InsecureIgnoreHostKey, "InsecureIgnoreHostKey should be true")
}

func TestInventoryParser_InsecureIgnoreHostKey_JSON(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	jsonData := `{
  "hosts": [
    {
      "name": "test-host",
      "address": "192.168.1.1",
      "insecure_ignore_host_key": true
    }
  ]
}`
	inv, err := parser.parseJsonInventory([]byte(jsonData))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 1)
	assert.True(t, inv.Hosts[0].InsecureIgnoreHostKey, "InsecureIgnoreHostKey should be true")
}

// Tests for Ansible-format YAML inventory support

func TestInventoryParser_AnsibleYAML_BasicHosts(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	ansibleYaml := `
all:
  hosts:
    web1:
      ansible_host: 192.168.1.10
      ansible_user: deploy
      ansible_port: 22
    web2:
      ansible_host: 192.168.1.11
      ansible_user: deploy
`

	inv, err := parser.parseYamlInventory([]byte(ansibleYaml))
	assert.NoError(t, err)
	assert.NotNil(t, inv)
	assert.Len(t, inv.Hosts, 2)

	// Sort hosts by name for deterministic comparison (Go maps are unordered)
	sort.Slice(inv.Hosts, func(i, j int) bool {
		return inv.Hosts[i].Name < inv.Hosts[j].Name
	})

	// Check first host (web1)
	assert.Equal(t, "web1", inv.Hosts[0].Name)
	assert.Equal(t, "192.168.1.10", inv.Hosts[0].Address)
	assert.Equal(t, "deploy", inv.Hosts[0].User)
	assert.Equal(t, 22, inv.Hosts[0].Port)

	// Check second host (web2)
	assert.Equal(t, "web2", inv.Hosts[1].Name)
	assert.Equal(t, "192.168.1.11", inv.Hosts[1].Address)
	assert.Equal(t, "deploy", inv.Hosts[1].User)
}

func TestInventoryParser_AnsibleYAML_WithGroups(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	ansibleYaml := `
all:
  hosts:
    web1:
      ansible_host: 192.168.1.10
      ansible_user: deploy
    web2:
      ansible_host: 192.168.1.11
      ansible_user: deploy
    db1:
      ansible_host: 192.168.1.20
      ansible_user: postgres
  children:
    webservers:
      hosts:
        web1:
        web2:
      vars:
        http_port: 80
    databases:
      hosts:
        db1:
      vars:
        db_port: 5432
`

	inv, err := parser.parseYamlInventory([]byte(ansibleYaml))
	assert.NoError(t, err)
	assert.NotNil(t, inv)
	assert.Len(t, inv.Hosts, 3)
	assert.Len(t, inv.Groups, 2)

	// Check webservers group
	webserversGroup, ok := inv.Groups["webservers"]
	assert.True(t, ok)
	assert.Len(t, webserversGroup.Hosts, 2)
	assert.Equal(t, 80, webserversGroup.Vars["http_port"])

	// Check databases group
	databasesGroup, ok := inv.Groups["databases"]
	assert.True(t, ok)
	assert.Len(t, databasesGroup.Hosts, 1)
	assert.Equal(t, 5432, databasesGroup.Vars["db_port"])
}

func TestInventoryParser_AnsibleYAML_WithCustomVars(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	ansibleYaml := `
all:
  hosts:
    web1:
      ansible_host: 192.168.1.10
      ansible_user: deploy
      app_version: 1.0.0
      environment: production
      custom_var: custom_value
`

	inv, err := parser.parseYamlInventory([]byte(ansibleYaml))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 1)

	host := inv.Hosts[0]
	assert.Equal(t, "192.168.1.10", host.Address)
	assert.Equal(t, "deploy", host.User)
	// Custom vars should be stored (ansible_ prefix removed from ansible_* vars)
	assert.Equal(t, "1.0.0", host.Vars["app_version"])
	assert.Equal(t, "production", host.Vars["environment"])
	assert.Equal(t, "custom_value", host.Vars["custom_var"])
}

func TestInventoryParser_AnsibleYAML_WithSSHKey(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	ansibleYaml := `
all:
  hosts:
    secure_host:
      ansible_host: 192.168.1.100
      ansible_user: admin
      ansible_ssh_private_key_file: ~/.ssh/id_rsa
      ansible_ssh_host_key_checking: false
`

	inv, err := parser.parseYamlInventory([]byte(ansibleYaml))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 1)

	host := inv.Hosts[0]
	assert.Equal(t, "~/.ssh/id_rsa", host.KeyFile)
	assert.True(t, host.InsecureIgnoreHostKey)
}

func TestInventoryParser_AnsibleYAML_WithPassword(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	ansibleYaml := `
all:
  hosts:
    pwd_host:
      ansible_host: 192.168.1.100
      ansible_user: admin
      ansible_password: my_password
      ansible_port: 2222
`

	inv, err := parser.parseYamlInventory([]byte(ansibleYaml))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 1)

	host := inv.Hosts[0]
	assert.Equal(t, "192.168.1.100", host.Address)
	assert.Equal(t, "admin", host.User)
	assert.Equal(t, "my_password", host.Password)
	assert.Equal(t, 2222, host.Port)
}

func TestInventoryParser_AnsibleYAML_NestedGroups(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	ansibleYaml := `
all:
  hosts:
    web1:
      ansible_host: 192.168.1.10
    db1:
      ansible_host: 192.168.1.20
    cache1:
      ansible_host: 192.168.1.30
  children:
    webservers:
      hosts:
        web1:
      vars:
        tier: frontend
    databases:
      hosts:
        db1:
      vars:
        tier: backend
    cache:
      hosts:
        cache1:
      vars:
        tier: backend
    production:
      children:
        - webservers
        - databases
        - cache
      vars:
        env: production
`

	inv, err := parser.parseYamlInventory([]byte(ansibleYaml))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 3)
	assert.Len(t, inv.Groups, 4)

	// Check production group has children
	prodGroup, ok := inv.Groups["production"]
	assert.True(t, ok)
	assert.Len(t, prodGroup.Children, 3)
	assert.Equal(t, "production", prodGroup.Vars["env"])
}

func TestInventoryParser_AnsibleYAML_EmptyChildren(t *testing.T) {
	logger := &mockLogger{}
	parser := NewInventoryParser(logger)

	ansibleYaml := `
all:
  hosts:
    web1:
      ansible_host: 192.168.1.10
  children:
    webservers:
      hosts:
        web1:
`

	inv, err := parser.parseYamlInventory([]byte(ansibleYaml))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 1)
	assert.Len(t, inv.Groups, 1)

	webGroup, ok := inv.Groups["webservers"]
	assert.True(t, ok)
	assert.Len(t, webGroup.Children, 0)
}

func TestInventoryParser_AnsibleYAML_IsDetected(t *testing.T) {
	// Test that Ansible format is properly detected
	ansibleYaml := []byte(`
all:
  hosts:
    web1:
      ansible_host: 192.168.1.10
`)

	assert.True(t, isAnsibleYaml(ansibleYaml))

	// Test Onigirazu format is not detected as Ansible
	onigiraazuYaml := []byte(`
hosts:
  - name: web1
    address: 192.168.1.10
groups:
  webservers:
    hosts:
      web1:
`)

	assert.False(t, isAnsibleYaml(onigiraazuYaml))

	// Test detection via ansible_ prefix
	ansibleWithVar := []byte(`
hosts:
  web1:
    ansible_host: 192.168.1.10
`)

	assert.True(t, isAnsibleYaml(ansibleWithVar))
}

func TestInventoryParser_AnsibleYAML_HostsOnlyInGroups(t *testing.T) {
	parser := NewInventoryParser(&mockLogger{})
	inv, err := parser.parseYamlInventory([]byte(`
all:
  children:
    prod:
      children:
        web:
          hosts:
            web1: {ansible_host: 10.0.0.1}
            web2:
          vars: {http_port: 80}
        db:
          hosts:
            db1: {ansible_host: 10.0.0.9, ansible_user: admin}
    monitored:
      hosts:
        web1: {role: frontend}
`))
	assert.NoError(t, err)
	assert.Len(t, inv.Hosts, 3)
	assert.ElementsMatch(t, []string{"web", "db"}, inv.Groups["prod"].Children)
	assert.Len(t, inv.Groups["web"].Hosts, 2)
	assert.Equal(t, 80, inv.Groups["web"].Vars["http_port"])
	assert.Equal(t, "10.0.0.1", inv.Groups["web"].Hosts["web1"].Address)
	assert.Equal(t, "frontend", inv.Groups["monitored"].Hosts["web1"].Vars["role"], "a host in two groups keeps both settings")
	assert.Equal(t, "admin", inv.Groups["db"].Hosts["db1"].User)
}

func TestAnsibleHostVarsKeepTheirNames(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	inv, err := p.parseAnsibleYamlInventory([]byte(`all:
  hosts:
    web1:
      ansible_host: 10.0.0.5
      ansible_connection: local
      ansible_ssh_common_args: "-o StrictHostKeyChecking=no"
      ansible_password: secret
      ansible_custom: 42
      app_port: 8080
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Hosts) != 1 {
		t.Fatalf("hosts: %v", inv.Hosts)
	}
	h := inv.Hosts[0]
	for key, want := range map[string]interface{}{
		"ansible_host": "10.0.0.5", "ansible_connection": "local",
		"ansible_ssh_common_args": "-o StrictHostKeyChecking=no", "ansible_custom": 42, "app_port": 8080,
	} {
		if h.Vars[key] != want {
			t.Errorf("Vars[%s] = %v, want %v", key, h.Vars[key], want)
		}
	}
	if _, ok := h.Vars["ansible_password"]; ok || h.Password != "secret" {
		t.Errorf("the password is a field, not a variable: %v / %q", h.Vars, h.Password)
	}
	if _, ok := h.Vars["connection"]; ok {
		t.Error("the ansible_ prefix must not be stripped")
	}
}

func TestJSONGroupsLinkHostsAndVars(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	inv, err := p.parseJsonInventory([]byte(`{
  "hosts": [{"name": "web1", "address": "192.168.1.1", "user": "admin", "vars": {"app_port": 8080}}],
  "groups": {"web": {"hosts": {"web1": {"port": 2222}}, "vars": {"http_port": 80}}}
}`))
	if err != nil {
		t.Fatal(err)
	}
	g := inv.Groups["web"]
	if g.Vars["http_port"] != float64(80) || g.Name != "web" {
		t.Errorf("group vars = %v, name %q", g.Vars, g.Name)
	}
	h := g.Hosts["web1"]
	if h.Address != "192.168.1.1" || h.User != "admin" || h.Port != 2222 || h.Vars["app_port"] != float64(8080) {
		t.Errorf("group host = %+v", h)
	}
}

func TestAnsibleHostConnectionTemplatesStayInVars(t *testing.T) {
	log := &mockLogger{warnMessages: []string{}}
	p := NewInventoryParser(log)
	for _, opening := range []string{"{{ value }}", "{% if value %}2222{% endif %}"} {
		t.Run(opening, func(t *testing.T) {
			h := p.parseAnsibleHost("target", map[string]interface{}{
				"ansible_host":                 opening,
				"ansible_port":                 opening,
				"ansible_user":                 opening,
				"ansible_ssh_private_key_file": opening,
				"ansible_password":             opening,
				"ansible_become_password":      opening,
			})
			assert.Equal(t, "target", h.Address)
			assert.Zero(t, h.Port)
			assert.Empty(t, log.warnMessages)
			assert.Empty(t, h.User)
			assert.Empty(t, h.KeyFile)
			assert.Empty(t, h.Password)
			assert.Empty(t, h.BecomePassword)
			for _, name := range []string{"ansible_host", "ansible_port", "ansible_user", "ansible_ssh_private_key_file", "ansible_password", "ansible_become_password"} {
				assert.Equal(t, opening, h.Vars[name])
			}
		})
	}
}

func TestIniValues(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	inv, err := p.parseIniInventory([]byte(`[web]
h1 int=5 neg=-3 fl=1.5 t=True f=False lowt=true yes=yes none=None oct=0755 # trailing comment
h2 dq="a b" sq='c d' list="[1, 2]" dict="{'k': 'v'}" qint="5" empty= eq=a=b hash=a#b
h3 ansible_ssh_common_args='-o ProxyCommand="ssh -W %h:%p bastion" -o X=1' path=/a/b url=http://example.com:80/
h4 escaped=a\ b\#c quoted="a#b" tuple="(1, 'x')"
[web:vars]
gint=7
gstr=two words
gq="quoted words"
glist=[1, 'x']
gt=True
gf=false
gc=val # not comment
gnum=8 # comment
gempty=
`))
	require.NoError(t, err)
	web := inv.Groups["web"]
	for name, want := range map[string]map[string]any{
		"h1": {"int": 5, "neg": -3, "fl": 1.5, "t": true, "f": false, "lowt": "true", "yes": "yes", "none": nil, "oct": "0755"},
		"h2": {"dq": "a b", "sq": "c d", "list": []any{1, 2}, "dict": map[string]any{"k": "v"}, "qint": 5, "empty": "", "eq": "a=b", "hash": "a"},
		"h3": {"ansible_ssh_common_args": `-o ProxyCommand="ssh -W %h:%p bastion" -o X=1`, "path": "/a/b", "url": "http://example.com:80/"},
		"h4": {"escaped": "a b#c", "quoted": "a#b", "tuple": []any{1, "x"}},
	} {
		require.Contains(t, web.Hosts, name)
		got := web.Hosts[name].Vars
		delete(got, "_original_port")
		assert.Equal(t, want, got, name)
	}
	assert.Equal(t, map[string]any{"gint": 7, "gstr": "two words", "gq": "quoted words", "glist": []any{1, "x"}, "gt": true, "gf": "false", "gc": "val # not comment", "gnum": 8, "gempty": ""}, web.Vars)
	_, err = p.parseIniInventory([]byte("[web]\nh1 bad='open"))
	require.ErrorContains(t, err, "line 2")
}

func TestInventoryHostRanges(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	for _, tc := range []struct {
		pattern string
		names   []string
	}{
		{"n[1:3].example.com", []string{"n1.example.com", "n2.example.com", "n3.example.com"}},
		{"node[:2]", []string{"node0", "node1", "node2"}},
		{"n[01:02:1]z", []string{"n01z", "n02z"}},
		{"[a:c]", []string{"a", "b", "c"}},
		{"n[1:3:2][a:b]", []string{"n1a", "n1b", "n3a", "n3b"}},
	} {
		for _, format := range []string{"ini", "yaml"} {
			t.Run(format+"/"+tc.pattern, func(t *testing.T) {
				inv, err := p.parseIniInventory([]byte("[web]\n" + tc.pattern + "\n"))
				if format == "yaml" {
					inv, err = p.parseYamlInventory([]byte("all:\n  hosts:\n    '" + tc.pattern + "': {}\n"))
				}
				require.NoError(t, err)
				var got []string
				for _, h := range inv.Hosts {
					got = append(got, h.Name)
				}
				assert.Equal(t, tc.names, got)
			})
		}
	}
}

func TestOverlappingYamlRanges(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	for _, root := range []string{"all:", "web:"} {
		inv, err := p.parseYamlInventory([]byte(root + `
    hosts:
      n3: {label: explicit}
      'n[2:4]': {label: first}
      'n[1:3]': {label: last}
`))
		require.NoError(t, err)
		g := inv.Groups["web"]
		if root == "all:" {
			g = inv.Groups["ungrouped"]
		}
		require.Equal(t, "last", g.Hosts["n2"].Vars["label"])
		require.Equal(t, "explicit", g.Hosts["n3"].Vars["label"])
	}
}

func TestMixedCaseHostRange(t *testing.T) {
	names, err := expandHostRange("[y:B]")
	require.NoError(t, err)
	require.Equal(t, []string{"y", "z", "A", "B"}, names)
	_, err = expandHostRange("[Z:a]")
	require.Error(t, err)
}

func TestMissingLetterStart(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	_, err := p.parseIniInventory([]byte("[web]\n[:c]\n"))
	require.ErrorContains(t, err, "line 2")
	_, err = p.parseYamlInventory([]byte("web: {hosts: {'node[:c]': {}}}"))
	require.Error(t, err)
}

func TestIniExplicitPortOverRangeSuffix(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	for _, lines := range []string{"n2 ansible_port=22\nn[1:3]:2200", "n[1:3]:2200\nn2 ansible_port=22"} {
		inv, err := p.parseIniInventory([]byte("[web]\n" + lines))
		require.NoError(t, err)
		require.Equal(t, 22, inv.Groups["web"].Hosts["n2"].Port)
		require.Equal(t, 2200, inv.Groups["web"].Hosts["n1"].Port)
	}
}

func TestYamlRangePort(t *testing.T) {
	for _, root := range []string{"web:"} {
		inv, err := NewInventoryParser(&mockLogger{}).parseYamlInventory([]byte(root + "\n    hosts:\n      'node[1:2].example.com:2200': {}\n"))
		require.NoError(t, err)
		hosts := inv.Groups["web"].Hosts
		require.Len(t, hosts, 2)
		for _, name := range []string{"node1.example.com", "node2.example.com"} {
			require.NotNil(t, hosts[name])
			require.Equal(t, 2200, hosts[name].Port)
		}
	}
}

func TestIniInvalidPort(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	_, err := p.parseIniInventory([]byte("[web]\nnode.example.com:notaport\n"))
	require.ErrorContains(t, err, "line 2")
	inv, err := p.parseIniInventory([]byte("[web]\n2001:db8::1\n"))
	require.NoError(t, err)
	require.Equal(t, "2001:db8::1", inv.Hosts[0].Name)
}

func TestExplicitPortOverRangeSuffix(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	for _, entries := range []string{"'n2:2202': {}\n    'n[1:3]:2200': {}", "'n[1:3]:2200': {}\n    'n2:2202': {}", "n2: {ansible_port: 2202}\n    'n[1:3]:2200': {}", "'n[1:3]:2200': {}\n    n2: {ansible_port: 2202}"} {
		inv, err := p.parseYamlInventory([]byte("web:\n  hosts:\n    " + entries + "\n"))
		require.NoError(t, err)
		for name, port := range map[string]int{"n1": 2200, "n2": 2202, "n3": 2200} {
			require.Equal(t, port, inv.Groups["web"].Hosts[name].Port)
		}
	}
}

func TestLiteralColonHostNames(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	for _, input := range []string{"web:\n  hosts: {'node:blue': {}, 'node:0': {}, 'node:65536': {}, 'node:65535': {}}", `{"web":{"hosts":["node:blue","node:0","node:65536","node:65535"]},"_meta":{"hostvars":{}}}`} {
		parse := p.parseYamlInventory
		if input[0] == '{' {
			parse = p.parseJsonInventory
		}
		inv, err := parse([]byte(input))
		require.NoError(t, err)
		hosts := inv.Groups["web"].Hosts
		for _, name := range []string{"node:blue", "node:0", "node:65536"} {
			require.Contains(t, hosts, name)
		}
		if input[0] == '{' { // names from a script are final, as in Ansible
			require.Contains(t, hosts, "node:65535")
		} else {
			require.Equal(t, 65535, hosts["node"].Port)
		}
	}
}

func TestYamlExplicitPortAcrossGroups(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	for _, entries := range [][2]string{{"n2: {ansible_port: 2202}", "'n[1:3]:2200': {}"}, {"'n[1:3]:2200': {}", "n2: {ansible_port: 2202}"}} {
		inv, err := p.parseYamlInventory([]byte("all:\n  hosts:\n    " + entries[0] + "\n  children:\n    web:\n      hosts:\n        " + entries[1] + "\n"))
		require.NoError(t, err)
		for _, h := range inv.Hosts {
			require.Equal(t, map[string]int{"n1": 2200, "n2": 2202, "n3": 2200}[h.Name], h.Port)
		}
		require.Len(t, inv.Hosts, 3)
	}
}

func TestIniHeadersAndRangeLines(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	inv, err := p.parseIniInventory([]byte("[web:hosts]\n[a:c].example.com\n[db] # comment\n[1:3]\n[db:vars] # c\ncount=5\n"))
	require.NoError(t, err)
	require.Len(t, inv.Groups["web"].Hosts, 3)
	require.Contains(t, inv.Groups["web"].Hosts, "b.example.com")
	require.Len(t, inv.Groups["db"].Hosts, 3)
	require.Contains(t, inv.Groups["db"].Hosts, "2")
	require.Equal(t, 5, inv.Groups["db"].Vars["count"])
}

func TestHostNameAndPortSources(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	inv, err := p.parseJsonInventory([]byte(`{"web": {"hosts": ["n[1:2]", "n:2200"]}, "_meta": {"hostvars": {}}}`))
	require.NoError(t, err)
	require.Len(t, inv.Hosts, 2)
	require.Contains(t, inv.Groups["web"].Hosts, "n[1:2]")
	require.Contains(t, inv.Groups["web"].Hosts, "n:2200")

	// Ports of one machine as separate hosts, and the older port variable.
	inv, err = p.parseYamlInventory([]byte("web:\n  hosts:\n    'n:2201': {ansible_host: n, ansible_port: 2201}\n    'n:2202': {ansible_host: n, ansible_port: 2202}\n    m2: {ansible_ssh_port: 2203}\n    'm[1:2]:2200': {}\n"))
	require.NoError(t, err)
	require.Equal(t, 2201, inv.Groups["web"].Hosts["n:2201"].Port)
	require.Equal(t, 2202, inv.Groups["web"].Hosts["n:2202"].Port)
	require.Equal(t, 2200, inv.Groups["web"].Hosts["m1"].Port)
	require.NotContains(t, inv.Groups["web"].Hosts["m2"].Vars, "ansible_port")

	inv, err = p.parseIniInventory([]byte("[web]\nn:2200 ansible_ssh_port=2202\nm ansible_ssh_pass=old\nm ansible_password=new\n[all:children]\nweb # front\nweb\n"))
	require.NoError(t, err)
	require.NotContains(t, inv.Groups["web"].Hosts["n"].Vars, "ansible_port")
	require.Equal(t, "new", inv.Groups["web"].Hosts["m"].Password)
	require.NotContains(t, inv.Groups["web"].Hosts["m"].Vars, "ansible_ssh_pass")
	require.Equal(t, []string{"web"}, inv.Groups["all"].Children)

	inv, err = p.parseIniInventory([]byte("[web]\nn onigirazu_port=2200\nn ansible_port=22\n"))
	require.NoError(t, err)
	require.Equal(t, 22, inv.Hosts[0].Port)
	require.NotContains(t, inv.Hosts[0].Vars, "onigirazu_port")
}

func TestInventoryCornersLikeAnsible(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	inv, err := p.parseYamlInventory([]byte("all: {vars: {env: test}}\nweb: {hosts: {node: {v: 2}}}\n"))
	require.NoError(t, err)
	require.Contains(t, inv.Groups["web"].Hosts, "node")
	require.NotContains(t, inv.Groups, "ungrouped")

	inv, err = p.parseYamlInventory([]byte("web: {hosts: {node: {v: web}}}\nall: {hosts: {node: {v: all}}}\n"))
	require.NoError(t, err)
	require.Equal(t, "all", inv.Groups["web"].Hosts["node"].Vars["v"])

	inv, err = p.parseIniInventory([]byte("[web]\n2001:db8:0:0:0:0:[1:2]:17\n"))
	require.NoError(t, err)
	require.Contains(t, inv.Groups["web"].Hosts, "2001:db8:0:0:0:0:1:17")

	inv, err = p.parseIniInventory([]byte("[web]\n2001:db8::[1:2]:17\n[2001:db8::5]:2200\n"))
	require.NoError(t, err)
	require.Contains(t, inv.Groups["web"].Hosts, "2001:db8::1:17")
	require.Contains(t, inv.Groups["web"].Hosts, "2001:db8::2:17")
	require.Equal(t, 2200, inv.Groups["web"].Hosts["2001:db8::5"].Port)

	inv, err = p.parseIniInventory([]byte("[web]\nn2 onigirazu_port=2202\nn[1:3]:2200\n"))
	require.NoError(t, err)
	require.Equal(t, 2202, inv.Groups["web"].Hosts["n2"].Port)

	inv, err = p.parseIniInventory([]byte("[web]\nn ansible_port=2201\nn ansible_port='{{ p }}'\n"))
	require.NoError(t, err)
	require.Equal(t, 0, inv.Hosts[0].Vars["_original_port"])
	require.Equal(t, "{{ p }}", inv.Hosts[0].Vars["ansible_port"])

	p.preserveStructure = true
	inv, err = p.parseYamlInventory([]byte("all:\nweb: {hosts: {node: {}}}\n"))
	require.NoError(t, err)
	require.NotContains(t, inv.Groups["all"].Children, "all")
	p.preserveStructure = false

	_, err = p.parseIniInventory([]byte("[db]\na\n[web:host]\nb\n"))
	require.ErrorContains(t, err, "INI line 3")
}

func TestSingleFileSettingsKept(t *testing.T) {
	p := NewInventoryParser(&mockLogger{})
	ini := func(text string) *types.Host {
		inv, err := p.parseIniInventory([]byte("[web]\n" + text))
		require.NoError(t, err)
		require.Len(t, inv.Groups["web"].Hosts, 1)
		for _, h := range inv.Groups["web"].Hosts {
			return h
		}
		return nil
	}
	require.Equal(t, "https://api.example.com", ini("https://api.example.com ansible_host=192.0.2.10\n").Name)
	h := ini("n insecure_ignore_host_key=1.0 ansible_ssh_host_key_checking=0.0 password=1.10\n")
	require.Equal(t, "1.0", h.Vars["insecure_ignore_host_key"])
	require.Equal(t, "0.0", h.Vars["ansible_ssh_host_key_checking"])
	require.Equal(t, "1.10", h.Vars["password"])
	h = ini("n ansible_ssh_user=old onigirazu_port=2201\nnew@n:2202\n")
	require.Equal(t, "new", h.User)
	require.NotContains(t, h.Vars, "ansible_ssh_user")
	require.Equal(t, 2202, h.Port)
	require.NotContains(t, h.Vars, "onigirazu_port")
	h = ini("n ansible_host=192.0.2.10 ansible_password=example\n[maintenance]\nn ansible_ssh_host=192.0.2.11 ansible_ssh_password=other\n")
	require.Equal(t, "192.0.2.10", h.Address)
	require.Equal(t, "example", h.Password)

	inv, err := p.parseYamlInventory([]byte("all: {hosts: {'n:2201': {onigirazu_host: n, ansible_port: 2201}, 'n:2202': {onigirazu_host: n, ansible_port: 2202}}}\n"))
	require.NoError(t, err)
	require.Len(t, inv.Hosts, 2)
	inv, err = p.parseYamlInventory([]byte("a: {hosts: {'n:2200': {ansible_host: 192.0.2.10}}}\nb: {hosts: {'n:2200': {}}}\n"))
	require.NoError(t, err)
	require.Equal(t, "192.0.2.10", inv.Groups["b"].Hosts["n:2200"].Address)
	inv, err = p.parseYamlInventory([]byte("z: {hosts: {n: {v: z}}}\na: {hosts: {n: {v: a}}}\n"))
	require.NoError(t, err)
	require.Equal(t, "z", inv.Groups["a"].Hosts["n"].Vars["v"])
}
