package logger

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnhancedPrintMasksRegisteredSecret(t *testing.T) {
	methods := []struct {
		name  string
		print func(*EnhancedLogger, string)
	}{
		{"PrintInitialization", func(l *EnhancedLogger, s string) {
			l.PrintInitialization(InitConfig{ConfigPath: s})
		}},
		{"PrintInventoryLoaded", func(l *EnhancedLogger, s string) {
			l.PrintInventoryLoaded(InventoryInfo{Path: s})
		}},
		{"PrintPlaybookLoaded", func(l *EnhancedLogger, s string) {
			l.PrintPlaybookLoaded(PlaybookInfo{Name: s})
		}},
		{"PrintExecutionStart", func(l *EnhancedLogger, _ string) {
			l.PrintExecutionStart()
		}},
		{"PrintPlayStart", func(l *EnhancedLogger, s string) {
			l.PrintPlayStart(s, 0, 1)
		}},
		{"PrintTaskStart", func(l *EnhancedLogger, s string) {
			l.PrintTaskStart(s, "192.0.2.30")
		}},
		{"PrintTaskEnd", func(l *EnhancedLogger, s string) {
			l.PrintTaskEnd(TaskResult{Name: s, Host: "192.0.2.30", Status: "OK"})
		}},
		{"PrintExecutionEnd", func(l *EnhancedLogger, s string) {
			l.PrintExecutionEnd(ExecutionSummary{HostResults: map[string]HostResultSummary{s: {Status: "OK"}}})
		}},
		{"PrintError", func(l *EnhancedLogger, s string) {
			l.PrintError(s, nil)
		}},
	}

	for _, mode := range []string{"verbose", "debug"} {
		for _, method := range methods {
			t.Run(mode+"/"+method.name, func(t *testing.T) {
				t.Cleanup(resetRedaction)
				var out bytes.Buffer
				var formatter DisplayFormatter = NewVerboseFormatter(false, &out)
				if mode == "debug" {
					formatter = NewDebugFormatter(&out)
				}
				l := &EnhancedLogger{output: &out, formatter: formatter}
				secret := mode + "-" + method.name + `-fixture"\&value`
				// Execution start has no input, so register part of its banner for this case.
				if method.name == "PrintExecutionStart" {
					secret = "EXECUTION START\n━━━━"
					if mode == "debug" {
						secret = "EXECUTION_START"
					}
				}
				Redact(secret)
				method.print(l, secret)
				escaped, err := json.Marshal(secret)
				require.NoError(t, err)
				assert.NotContains(t, out.String(), secret)
				assert.NotContains(t, out.String(), strings.Trim(string(escaped), `"`))
				assert.Contains(t, out.String(), "***")
				if mode == "debug" {
					assert.True(t, json.Valid(out.Bytes()), "debug output must remain valid JSON")
				}
			})
		}
	}
}
