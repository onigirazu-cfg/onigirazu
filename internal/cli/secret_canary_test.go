package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/onigirazu-cfg/onigirazu/internal/audit"
	"github.com/onigirazu-cfg/onigirazu/internal/vault"
)

func TestSecretCanary(t *testing.T) {
	const single = `canary-67f092-"\&<>-end`
	const multiline = "canary-b981-first\ncanary-b981-second"
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", dir)
	t.Setenv("ANSIBLE_CONFIG", filepath.Join(dir, "ansible.cfg"))
	t.Setenv("ANSIBLE_VAULT_IDENTITY_LIST", "")
	t.Setenv("ANSIBLE_VAULT_PASSWORD_FILE", filepath.Join(dir, "vault-key"))
	t.Chdir(dir)

	write := func(name, data string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
		return path
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(b)
	}
	writeYAML := func(name string, data any) string {
		t.Helper()
		b, err := yaml.Marshal(data)
		require.NoError(t, err)
		return write(name, string(b))
	}

	key := "canary-fixture-key"
	write("vault-key", key+"\n")
	encrypted, err := vault.Encrypt([]byte(multiline), vault.Secret{Password: []byte(key)})
	require.NoError(t, err)
	vaulted := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!vault", Value: string(encrypted), Style: yaml.TaggedStyle | yaml.LiteralStyle}
	inv := writeYAML("hosts.yml", map[string]any{"all": map[string]any{
		"vars": map[string]any{
			"fixture_alias": single,
			"fixture_vault": vaulted,
		},
		"hosts": map[string]any{
			"canary-failure": map[string]any{"ansible_connection": "local"},
			"canary-stderr":  map[string]any{"ansible_connection": "local"},
			"canary-local":   map[string]any{"ansible_connection": "local", "ansible_become_pass": single},
		},
	}})
	state := filepath.Join(dir, "play.state")
	outputs := map[string]string{}
	command := func(args ...string) error {
		root := NewRootCommand()
		root.SetArgs(append(args, "--no-color", "-i", inv, "--state", state))
		return root.Execute()
	}
	capture := func(run func()) (string, string) {
		t.Helper()
		stdout, stderr := os.Stdout, os.Stderr
		out, err := os.CreateTemp(dir, "stdout-")
		require.NoError(t, err)
		defer out.Close()
		log, err := os.CreateTemp(dir, "stderr-")
		require.NoError(t, err)
		defer log.Close()
		func() {
			os.Stdout, os.Stderr = out, log
			defer func() { os.Stdout, os.Stderr = stdout, stderr }()
			run()
		}()
		return read(out.Name()), read(log.Name())
	}
	capture(func() {
		orphanPath := filepath.Join(dir, "orphan-"+single)
		play := "- name: Seed managed resource\n  hosts: canary-local\n  gather_facts: false\n  tasks:\n    - name: " + strconv.Quote("seed "+single) + "\n      copy:\n        dest: " + strconv.Quote(orphanPath) + "\n        content: seed\n"
		pb := write("play.yml", play)
		require.NoError(t, command("apply", pb, "--no-destroy"))
		require.FileExists(t, orphanPath)
	})

	pb := write("play.yml", fmt.Sprintf(`- name: %q
  hosts: canary-local
  gather_facts: false
  tasks:
    - name: %q
      shell: |
        printf '%%s\n' "$CANARY"
        printf '%%s\n' "$CANARY" >&2
      environment:
        CANARY: "{{ fixture_alias }}"
      check_mode: false
    - debug:
        msg: "{{ fixture_vault }}"
    - name: %q
      copy:
        dest: %q
        content: "{{ fixture_alias }}\n{{ fixture_vault }}\n"
- name: Failure
  hosts: canary-failure:canary-stderr
  gather_facts: false
  tasks:
    - fail:
        msg: "{{ fixture_vault }}\n{{ fixture_alias }}"
      when: inventory_hostname == 'canary-failure'
      check_mode: false
    - name: multi-line stderr
      shell: |
        printf '%%s\n' "$CANARY" >&2
        exit 3
      environment:
        CANARY: "{{ fixture_vault }}"
      when: inventory_hostname == 'canary-stderr'
      check_mode: false
  verify:
    - file: {path: %q}
    - command: {cmd: "printf '%%s\n' '{{ fixture_vault }}' >&2; exit 3"}
`, "play "+single, "command "+single, "copy "+single, filepath.Join(dir, "target"), filepath.Join(dir, "missing-"+single)))
	for _, format := range []string{"text", "json", "yaml"} {
		write("target", "old\n")
		out, log := capture(func() {
			require.Error(t, command("apply", pb, "-o", format, "--diff", "--no-destroy", "--log-level", "debug", "--log-format", formatForCanaryLog(format)))
		})
		require.Equal(t, single+"\n"+multiline+"\n", read(filepath.Join(dir, "target")), "copy content")
		outputs["apply_"+format] = out
		if format != "text" {
			outputs["apply_log_"+formatForCanaryLog(format)] = log
		} else {
			start := strings.Index(out, "--- ")
			require.NotEqual(t, -1, start, "apply diff header")
			outputs["apply_diff"] = out[start:]
		}
	}
	outputs["execution_cache"] = read(filepath.Join(dir, ".onigirazu", "cache", "executions", "current.json"))
	auditFiles, err := filepath.Glob(filepath.Join(getAuditPath(), "*", "record.json"))
	require.NoError(t, err)
	require.NotEmpty(t, auditFiles)
	var auditID string
	shellRuns := 0
	for i, path := range auditFiles {
		data := read(path)
		outputs[fmt.Sprintf("audit_record_%d", i)] = data
		var record audit.ExecutionRecord
		require.NoError(t, json.Unmarshal([]byte(data), &record))
		if record.FailedTasks > 0 {
			auditID = record.ID
		}
		for _, play := range record.Plays {
			for _, task := range play.Tasks {
				if strings.HasPrefix(task.Name, "command ") {
					shellRuns++
					var output map[string]any
					require.NoError(t, json.Unmarshal([]byte(task.Output), &output))
					for _, field := range []string{"stdout", "stderr"} {
						value, ok := output[field].(string)
						require.True(t, ok, field)
						outputs[fmt.Sprintf("audit_command_%s_%d", field, shellRuns-1)] = value
					}
				}
			}
		}
	}
	require.Equal(t, 3, shellRuns)
	require.NotEmpty(t, auditID)
	for _, format := range []string{"json", "markdown"} {
		outputs["audit_show_"+format], _ = capture(func() {
			require.NoError(t, command("audit", "show", auditID, "--format", format))
		})
	}
	for _, format := range []string{"text", "json", "csv", "markdown"} {
		outputs["audit_list_"+format], _ = capture(func() {
			require.NoError(t, command("audit", "list", "--format", format))
		})
	}
	for _, format := range []string{"json", "csv", "markdown"} {
		path := filepath.Join(dir, "audit-export."+format)
		capture(func() {
			require.NoError(t, command("audit", "export", "--format", format, "--output", path))
		})
		outputs["audit_export_"+format] = read(path)
	}
	outputs["audit_stats"], _ = capture(func() {
		require.NoError(t, command("audit", "stats"))
	})
	outputs["audit_host"], _ = capture(func() {
		require.NoError(t, command("audit", "host", "canary-failure"))
	})
	// Audit show in text format, the HTML summary, and metadata.json omit task text.

	// The state keeps task names and keys for matching. Use the same task inputs
	// with ordinary names to exercise persisted error and output masking.
	quoted := strconv.Quote(single)
	statePlay := write("state-play.yml", strings.ReplaceAll(read(pb), quoted[1:len(quoted)-1], "ordinary-name"))
	capture(func() {
		require.Error(t, command("apply", statePlay, "--no-destroy"))
	})
	outputs["state"] = read(state)
	// diff prints arguments as the playbook has them: only an inline !vault value is decrypted there
	diffPlay := writeYAML("diff-play.yml", []any{map[string]any{"name": "Inline", "hosts": "canary-local", "tasks": []any{
		map[string]any{"name": "inline value", "copy": map[string]any{"dest": filepath.Join(dir, "inline"), "content": vaulted}},
	}}})
	outputs["diff_detailed"], _ = capture(func() {
		require.NoError(t, command("diff", diffPlay, "--detailed"))
	})
	require.Equal(t, "\"*** name\"", scrubYAML(single+" name")) // a bare *** is a YAML alias

	hooks := make(chan string, 8)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		hooks <- string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	webhook := func() string {
		select {
		case body := <-hooks:
			return body
		case <-time.After(5 * time.Second):
			t.Fatal("no webhook payload")
			return ""
		}
	}
	write("target", "old\n")
	capture(func() {
		report := func(kind, format string, extra ...string) string {
			path := filepath.Join(dir, kind+"-"+format)
			require.Error(t, command(append([]string{kind, pb, "--format", format, "--output", path}, extra...)...))
			return read(path)
		}
		for _, format := range []string{"text", "json", "html", "markdown"} {
			outputs["plan_"+format] = report("plan", format)
			out := report("drift", format, "--notify", hook.URL)
			outputs["drift_"+format] = out
			if format == "json" {
				var got DriftReport
				require.NoError(t, json.Unmarshal([]byte(out), &got))
				require.Len(t, got.Orphans, 1)
				require.Equal(t, "file", got.Orphans[0].Type)
			}
			outputs["drift_webhook_"+format] = webhook()
		}
		paths, err := filepath.Glob(filepath.Join(dir, ".onigirazu", "drift-history", "*.json"))
		require.NoError(t, err)
		require.Len(t, paths, 4)
		for i, path := range paths {
			outputs[fmt.Sprintf("drift_history_%d", i)] = read(path)
		}
		for _, format := range []string{"text", "json"} {
			outputs["verify_"+format] = report("verify", format)
		}
		profile := write("profile.yml", fmt.Sprintf("name: local\nbecome: false\ncontrols:\n  - id: fixture\n    title: %q\n    check: {file: {path: %q}}\n", "control "+single, filepath.Join(dir, "missing-"+single)))
		for _, format := range []string{"text", "json", "html", "markdown"} {
			complyOutput := filepath.Join(dir, "comply."+format)
			require.Error(t, command("comply", "--profile", profile, "--format", format, "--output", complyOutput))
			outputs["comply_"+format] = read(complyOutput)
		}

		_, failed, err := runListenJob(&listenJob{
			rule: &ListenRule{Playbook: pb, DriftOnly: true, Notify: []string{hook.URL}, NotifyOK: true},
			args: []string{pb, "--check", "--diff"}, inventory: inv,
		})
		require.NoError(t, err)
		require.Positive(t, failed)
		outputs["listen_notification"] = webhook()

		// Run the actual serve worker, then read the result and events through its HTTP handlers.
		job := ServeJob{Name: "canary", Kind: "drift", Playbook: pb, Inventory: inv, Notify: []NotifyTarget{{URL: hook.URL, Format: "json"}}}
		var serveLog bytes.Buffer
		cfg := &ServeConfig{DataDir: filepath.Join(dir, "serve"), Retain: 5, Auth: ServeAuth{UserHeader: "X-User"}, Jobs: []ServeJob{job}}
		s, err := newServer(cfg, &serveLog)
		require.NoError(t, err)
		run, err := s.request(&cfg.Jobs[0], "test", nil)
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		done := make(chan struct{})
		go func() { defer close(done); s.worker(ctx) }()
		func() {
			defer func() { cancel(); <-done; s.notifyWait.Wait() }()
			serveWaitActivity(t, s, 0, 0)
			outputs["serve_notification"] = webhook()
		}()
		outputs["serve_log"] = serveLog.String()
		outputs["serve_stored_result"] = read(filepath.Join(cfg.DataDir, "results", run.ID+".json"))
		for _, suffix := range []string{"", "/events"} {
			req := httptest.NewRequest(http.MethodGet, "/api/results/"+run.ID+suffix, nil)
			req.Header.Set("X-User", "viewer")
			w := httptest.NewRecorder()
			s.mux().ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			if suffix == "" {
				outputs["serve_result_api"] = w.Body.String()
				var result JobResult
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
				outputs["serve_summary"] = result.Summary
			} else {
				outputs["serve_progress"] = w.Body.String()
			}
		}

		for _, tool := range []struct {
			label, name string
			args        map[string]string
		}{
			{"plan", "plan", map[string]string{"playbook": pb}},
			{"drift", "drift", map[string]string{"playbook": pb}},
			{"verify", "verify", map[string]string{"playbook": pb}},
			{"inventory_host", "inventory_host", map[string]string{"host": "canary-local"}},
			{"audit_run", "audit_run", map[string]string{"id": auditID}},
			{"error", "inventory_host", map[string]string{"host": single}},
		} {
			var out bytes.Buffer
			params, err := json.Marshal(map[string]any{"name": tool.name, "arguments": tool.args})
			require.NoError(t, err)
			in := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":%s}`+"\n", params)
			require.NoError(t, runMCP(context.Background(), &mcpOptions{inventory: inv}, strings.NewReader(in), &out))
			var resp struct {
				Result struct {
					Content []struct{ Text string }
					IsError bool
				}
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &resp))
			require.Equal(t, tool.label == "error", resp.Result.IsError, tool.label)
			require.Len(t, resp.Result.Content, 1)
			outputs["mcp_"+tool.label] = resp.Result.Content[0].Text
			outputs["mcp_wire_"+tool.label] = out.String()
		}
	})
	// Managed state and undo snapshots deliberately keep real values for undo.

	for _, name := range slices.Sorted(maps.Keys(outputs)) {
		out := outputs[name]
		t.Run(name, func(t *testing.T) {
			require.NotEmpty(t, strings.TrimSpace(out))
			if !strings.Contains(out, "***") {
				t.Error("no redaction marker")
			}
			for _, value := range append([]string{single, multiline}, strings.Split(multiline, "\n")...) {
				if len(value) < 4 {
					continue
				}
				encoded, err := json.Marshal(value)
				require.NoError(t, err)
				goQuoted := strconv.Quote(value)
				for _, form := range []string{value, string(encoded[1 : len(encoded)-1]), html.EscapeString(value), goQuoted[1 : len(goQuoted)-1]} {
					if strings.Contains(out, form) {
						t.Error("output contains an artificial secret or an escaped form")
						break
					}
				}
			}
		})
	}
}

func formatForCanaryLog(format string) string {
	if format == "json" {
		return "json"
	}
	return "text"
}
