package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateLiteralWarnings(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0700))
		require.NoError(t, os.WriteFile(p, []byte(body), 0600))
	}
	write("play.yml", `- hosts: all
  vars:
    v: '{{ ''\n'' }}'
    plain: "{{ '\n' }}"
    raw: '{% raw %}{{ ''\t'' }}{% endraw %}'
    statement: '{% set s = ''\t'' %}'
    unchanged: '{{ ''\d'' }} {{ ''plain'' }}'
    multi: '{{ ''plain'' }}
      {{ ''s3cr3t-value\n'' }}'
  roles: [demo]
  tasks:
    - debug:
        msg: '{{ ''}} {{'' ~ ''\\'' }}'
      when: '''\\'' | length == 1'
`)
	write("roles/demo/tasks/main.yml", `- debug:
    msg: '{{ ''\t'' }}'
`)
	write("roles/demo/vars/main.yml", `folded: >-
  {{ 'plain' }}
  {{ '\t' }}
  {{ '\n' }}
`)
	var buf bytes.Buffer
	cmd := newValidateCmd()
	cmd.SetErr(&buf)
	require.NoError(t, runValidate(cmd, []string{filepath.Join(dir, "play.yml")}))
	out := buf.String()
	require.Equal(t, 6, bytes.Count(buf.Bytes(), []byte("warning:")), out)
	for _, part := range []string{"play.yml:3: a string", "play.yml:9: a string", "play.yml:13: a string", "roles/demo/tasks/main.yml:2: a string", "roles/demo/vars/main.yml:3: a string", "roles/demo/vars/main.yml:4: a string", "double-quoted YAML"} {
		require.Contains(t, out, part)
	}
	// the literal itself may be a secret
	require.NotContains(t, out, "s3cr3t")
}

func TestLiteralWarningTree(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "tree")
	for path, text := range map[string]string{
		"play.yml": `roles: [{role: one}, {name: two}]
import_role: {name: three}
ansible.builtin.include_role: {name: four}
import_playbook: sub/play.yaml
vars_files: [missing.yml, ../outside.yml, link.yml, '{{ dynamic }}.yml']
`,
		"sub/play.yaml": `include_tasks: {file: tasks.yml}
import_tasks: ../other.yml
include_vars: {file: ../vars.yml}
import_playbook: ../play.yml`,
		"sub/tasks.yml": "", "vars.yml": "", "other.yml": "", "../outside.yml": "",
		"roles/one/tasks/extra.yaml": "", "roles/two/vars/main.yml": "", "roles/three/handlers/main.yml": "", "roles/four/defaults/main.yaml": "",
	} {
		if text == "" {
			text = `msg: '{{ ''\n'' ~ ''\t'' }}'`
		}
		file := filepath.Join(dir, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0700))
		require.NoError(t, os.WriteFile(file, []byte(text), 0600))
	}
	require.NoError(t, os.Symlink("../outside.yml", filepath.Join(dir, "link.yml")))
	var out bytes.Buffer
	warnLiterals(&out, filepath.Join(dir, "play.yml"))
	require.Equal(t, 7, bytes.Count(out.Bytes(), []byte("warning:")), out.String())
	require.NotContains(t, out.String(), "outside.yml")
	require.NotContains(t, out.String(), "link.yml")
}

func TestValidatePlayKeywordWarning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "play.yml")
	require.NoError(t, os.WriteFile(path, []byte("- name: demo\n  hosts: all\n  order: sorted\n  tasks: [{debug: {msg: ok}}]\n"), 0600))
	var buf bytes.Buffer
	cmd := newValidateCmd()
	cmd.SetErr(&buf)
	require.NoError(t, runValidate(cmd, []string{path}))
	require.Equal(t, 1, bytes.Count(buf.Bytes(), []byte(`play "demo": order is not supported and has no effect`)))
}
