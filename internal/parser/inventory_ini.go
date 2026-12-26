package parser

import (
	"bufio"
	"fmt"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// Host lines use POSIX shlex rules, including comments within words.
func iniWords(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote byte
	started := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote == 0 && c == '#' {
			break
		}
		if quote == 0 && (c == ' ' || c == '\t' || c == '\r') {
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
			continue
		}
		started = true
		switch {
		case c == '\\' && quote != '\'':
			i++
			if i == len(line) {
				return nil, fmt.Errorf("trailing escape")
			}
			if quote == '"' && line[i] != '"' && line[i] != '\\' {
				word.WriteByte('\\')
			}
			word.WriteByte(line[i])
		case quote == 0 && (c == '\'' || c == '"'):
			quote = c
		case c == quote && quote != 0:
			quote = 0
		default:
			word.WriteByte(c)
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unclosed quote")
	}
	if started {
		words = append(words, word.String())
	}
	return words, nil
}

func iniValue(key, text string) any {
	// Quoted strings in :vars still need their literal quotes removed.
	value, literal := expression.PythonLiteral(text)
	if str, ok := value.(string); literal && ok {
		text = str
	}
	switch key {
	case "ansible_password", "ansible_ssh_pass", "ansible_ssh_password", "onigirazu_password",
		"ansible_become_password", "ansible_become_pass", "ansible_sudo_pass", "onigirazu_become_password":
		logger.Redact(text)
		return text
	case "ansible_user", "ansible_ssh_user", "onigirazu_user", "ansible_host", "ansible_ssh_host", "onigirazu_host",
		"ansible_ssh_private_key_file", "ansible_private_key_file", "onigirazu_ssh_private_key_file",
		"ansible_ssh_certificate_file", "onigirazu_ssh_certificate_file", "ansible_ssh_common_args", "ansible_ssh_extra_args":
		return text
	}
	if literal {
		return value
	}
	return text
}

func parseIniHostLine(line string) ([]string, map[string]any, error) {
	words, err := iniWords(line)
	if err != nil {
		return nil, nil, err
	}
	if len(words) == 0 {
		return nil, nil, nil
	}
	spec := words[0]
	vars := map[string]any{}
	if user, address, ok := strings.Cut(spec, "@"); ok {
		vars["ansible_user"] = user
		spec = address
	}
	names, port, err := expandHostPattern(spec, true)
	if err != nil {
		return nil, nil, err
	}
	if port != 0 {
		vars["ansible_port"] = port
	}
	for _, word := range words[1:] {
		if key, value, ok := strings.Cut(word, "="); ok {
			vars[key] = iniValue(key, value)
		}
	}
	return names, vars, nil
}

func (p *InventoryParser) parseIniInventory(data []byte) (*types.Inventory, error) {
	inv := &types.Inventory{Groups: map[string]*types.Group{}}
	group := func(name string) *types.Group {
		if inv.Groups[name] == nil {
			inv.Groups[name] = &types.Group{Name: name, Hosts: map[string]*types.Host{}, Vars: map[string]any{}}
		}
		return inv.Groups[name]
	}
	var current *types.Group
	var section string
	hosts := map[string]*types.Host{}
	var order []string
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for lineNum := 1; scanner.Scan(); lineNum++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		header, _, _ := strings.Cut(line, "#")
		header = strings.TrimSpace(header)
		if strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]") && !hostRange.MatchString(header) {
			name, kind, found := strings.Cut(header[1:len(header)-1], ":")
			if !found || kind == "hosts" || kind == "children" || kind == "vars" {
				current, section = group(name), kind
				continue
			}
		}
		if current == nil {
			current = group("ungrouped")
		}
		switch section {
		case "children":
			current.Children = appendUnique(current.Children, line)
		case "vars":
			if key, value, ok := strings.Cut(line, "="); ok {
				key = strings.TrimSpace(key)
				current.Vars[key] = iniValue(key, strings.TrimSpace(value))
			}
		default:
			names, vars, err := parseIniHostLine(line)
			if err != nil {
				return nil, fmt.Errorf("INI line %d: %w", lineNum, err)
			}
			for _, suffix := range []string{"host", "user", "port", "ssh_private_key_file", "password"} {
				if v, ok := vars["onigirazu_"+suffix]; ok {
					vars["ansible_"+suffix] = v
					delete(vars, "onigirazu_"+suffix)
				}
			}
			for _, name := range names {
				entry := p.parseAnsibleHost(name, vars)
				if hosts[name] == nil {
					hosts[name] = entry
					order = append(order, name)
				} else {
					hosts[name].MergeInventoryHost(name, entry)
				}
				current.Hosts[name] = hosts[name]
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading INI inventory: %w", err)
	}
	for _, name := range order {
		h := hosts[name]
		if h.Port == 0 {
			h.Vars["_original_port"] = 0
			h.Port = 22
		}
		inv.Hosts = append(inv.Hosts, *h)
	}
	p.logger.Info("Parsed INI inventory: %d groups, %d hosts", len(inv.Groups), len(inv.Hosts))
	return inv, nil
}
