package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/execution"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
)

func TestWriteRunResultMasksRegisteredSecret(t *testing.T) {
	for _, format := range []string{"json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			secret := `run-output-` + format + `-fixture"\&value`
			const host = "192.0.2.20"
			logger.Redact(secret)
			result := &types.PlaybookResult{Failed: true, Plays: []types.PlayResult{{Hosts: []types.HostResult{{
				Host: host, Failed: true,
				Tasks: []types.TaskResult{{TaskName: "check " + secret, Failed: true, Error: "error " + secret}},
			}}}}}
			var out bytes.Buffer
			writeRunResult(&out, format, result, "site.yml", time.Now())
			escaped, err := json.Marshal(secret)
			require.NoError(t, err)
			assert.NotContains(t, out.String(), secret)
			assert.NotContains(t, out.String(), strings.Trim(string(escaped), `"`))
			assert.Contains(t, out.String(), "***")

			var doc struct {
				Status      string `json:"status" yaml:"status"`
				TotalHosts  int    `json:"total_hosts" yaml:"total_hosts"`
				TotalFailed int    `json:"total_failed" yaml:"total_failed"`
				Tasks       []struct {
					Name        string `json:"name" yaml:"name"`
					Total       int    `json:"total" yaml:"total"`
					HostResults map[string]struct {
						Hostname string
						Status   string
						Error    string
						Output   string
					} `json:"host_results" yaml:"host_results"`
				}
			}
			unmarshal := json.Unmarshal
			if format == "yaml" {
				unmarshal = yaml.Unmarshal
			}
			require.NoError(t, unmarshal(out.Bytes(), &doc))
			assert.Equal(t, "failed", doc.Status)
			assert.Equal(t, 1, doc.TotalHosts)
			assert.Equal(t, 1, doc.TotalFailed)
			require.Len(t, doc.Tasks, 1)
			assert.Equal(t, 1, doc.Tasks[0].Total)
			assert.Equal(t, "check ***", doc.Tasks[0].Name)
			taskHost, ok := doc.Tasks[0].HostResults[host]
			require.True(t, ok)
			assert.Equal(t, host, taskHost.Hostname)
			assert.Equal(t, "failed", taskHost.Status)
			assert.Equal(t, "error ***", taskHost.Error)
			assert.Equal(t, "error ***", taskHost.Output)
		})
	}
}

func TestWriteRunResultKeepsHostNameContainingRegisteredValue(t *testing.T) {
	const value = "report-host-fixture"
	const host = value + ".example.com"
	logger.Redact(value)
	result := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{
		Host: host, Tasks: []types.TaskResult{{TaskName: "check " + value, Success: true}},
	}}}}}
	var out bytes.Buffer
	writeRunResult(&out, "json", result, "site.yml", time.Now())
	var doc execution.ExecutionResult
	require.NoError(t, json.Unmarshal(out.Bytes(), &doc))
	require.Contains(t, doc.HostResults, host)
	assert.Equal(t, host, doc.HostResults[host].Hostname)
	require.Len(t, doc.Tasks, 1)
	require.Contains(t, doc.Tasks[0].HostResults, host)
	assert.Equal(t, host, doc.Tasks[0].HostResults[host].Hostname)
	assert.Equal(t, "check ***", doc.Tasks[0].Name)
}

func TestWriteRunResult(t *testing.T) {
	result := &types.PlaybookResult{
		Failed: true,
		Plays: []types.PlayResult{{Name: "p", Hosts: []types.HostResult{{
			Host: "web1", Failed: true,
			Tasks: []types.TaskResult{{TaskName: "t", Failed: true, Error: "boom"}},
		}}}},
	}

	var out bytes.Buffer
	writeRunResult(&out, "json", result, "site.yml", time.Now())
	var doc map[string]interface{}
	require.NoError(t, json.Unmarshal(out.Bytes(), &doc), "stdout is one JSON document")
	assert.Equal(t, "failed", doc["status"])
	assert.NotContains(t, doc, "playbook_result")

	out.Reset()
	writeRunResult(&out, "yaml", result, "site.yml", time.Now())
	var ydoc map[string]interface{}
	require.NoError(t, yaml.Unmarshal(out.Bytes(), &ydoc))
	assert.Equal(t, "failed", ydoc["status"])
	assert.Contains(t, ydoc, "total_failed", "YAML keys are the JSON ones")
}
