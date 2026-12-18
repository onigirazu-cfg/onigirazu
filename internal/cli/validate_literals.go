package cli

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"gopkg.in/yaml.v3"
)

// Warnings are best effort. Use the source nodes for line numbers and a
// rooted filesystem so even symlinks cannot lead outside the playbook tree.
func warnLiterals(out io.Writer, playbook string) {
	dir := filepath.Dir(playbook)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer root.Close()
	files := root.FS()
	seen := map[string]bool{}
	queue := []string{filepath.Base(playbook)}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] || !fs.ValidPath(name) {
			continue
		}
		seen[name] = true
		info, err := fs.Stat(files, name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			continue
		}
		lines := bytes.Split(data, []byte("\n"))
		dec := yaml.NewDecoder(bytes.NewReader(data))
		for {
			var doc yaml.Node
			if dec.Decode(&doc) != nil {
				break
			}
			walkLiteralValues(&doc, "", func(node *yaml.Node, kind string) {
				text := node.Value
				if strings.Contains(text, `\`) {
					warnScalar(out, filepath.Join(dir, name), node, lines)
				}
				if text == "" || strings.Contains(text, "{{") || filepath.IsAbs(text) {
					return
				}
				switch kind {
				case "import_tasks", "include_tasks", "import_playbook", "vars_files", "include_vars":
					queue = append(queue, filepath.Join(filepath.Dir(name), text))
				case "roles", "import_role", "include_role":
					if !filepath.IsLocal(text) {
						return
					}
					for _, sub := range []string{"tasks", "handlers", "vars", "defaults"} {
						folder := filepath.Join("roles", text, sub)
						entries, _ := fs.ReadDir(files, folder)
						for _, entry := range entries {
							if ext := filepath.Ext(entry.Name()); ext == ".yml" || ext == ".yaml" {
								queue = append(queue, filepath.Join(folder, entry.Name()))
							}
						}
					}
				}
			})
		}
	}
}

// Keep the directive through lists and through the corresponding name/file
// fields of long-form actions. Mapping keys themselves are never templated.
func walkLiteralValues(n *yaml.Node, kind string, visit func(*yaml.Node, string)) {
	switch n.Kind {
	case yaml.ScalarNode:
		visit(n, kind)
	case yaml.MappingNode:
		for i := 0; i < len(n.Content); i += 2 {
			key := strings.TrimPrefix(strings.TrimPrefix(n.Content[i].Value, "ansible.builtin."), "ansible.legacy.")
			switch kind {
			case "roles", "import_role", "include_role":
				if key == "name" || key == "role" {
					key = kind
				}
			case "include_tasks", "import_tasks", "include_vars", "import_playbook":
				if key == "file" || key == "_raw_params" {
					key = kind
				}
			}
			walkLiteralValues(n.Content[i+1], key, visit)
		}
	default:
		for _, child := range n.Content {
			walkLiteralValues(child, kind, visit)
		}
	}
}

func warnScalar(out io.Writer, path string, node *yaml.Node, lines [][]byte) {
	text := node.Value
	line := node.Line
	// YAML keeps backslashes of plain, single-quoted and block scalars, so
	// counting them finds the source line. A double-quoted scalar has its
	// own escapes; its warnings point at the line where it starts.
	counted := node.Style&yaml.DoubleQuotedStyle == 0
	if node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		line++
	}
	previous, slashes, last := 0, 0, 0
	template.WalkInterpolations(text, func(offset int, code string) {
		cursor := offset + 2
		for _, lit := range expression.ChangedLiterals(code) {
			found := strings.Index(text[cursor:], lit)
			if found < 0 {
				continue
			}
			start := cursor + found
			cursor = start + len(lit)
			if counted {
				slashes += strings.Count(text[previous:start], `\`)
				previous = start
				for line <= len(lines) {
					count := bytes.Count(lines[line-1], []byte(`\`))
					if count > slashes {
						break
					}
					slashes -= count
					line++
				}
			}
			if line == last {
				continue
			}
			last = line
			// The literal itself is not printed: it may hold a secret.
			fmt.Fprintf(out, `warning: %s:%d: a string in {{ }} keeps its backslashes as written, as in Ansible (earlier onigirazu versions decoded them). For a newline or tab use a double-quoted YAML string such as "{{ 'a\nb' }}", where YAML turns \n into a newline.`+"\n", path, line)
		}
	})
}
