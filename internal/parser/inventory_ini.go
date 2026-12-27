package parser

import (
	"bufio"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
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
		"ansible_become_password", "ansible_become_pass", "ansible_sudo_pass", "onigirazu_become_password", "password":
		logger.Redact(text)
		return text
	case "ansible_user", "ansible_ssh_user", "onigirazu_user", "ansible_host", "ansible_ssh_host", "onigirazu_host",
		"ansible_ssh_private_key_file", "ansible_private_key_file", "onigirazu_ssh_private_key_file",
		"ansible_ssh_certificate_file", "onigirazu_ssh_certificate_file", "ansible_ssh_common_args", "ansible_ssh_extra_args",
		"address", "user", "key_file",
		// 1.0 must not turn into the 1 that switches host key checking off
		"insecure_ignore_host_key", "onigirazu_insecure_ignore_host_key", "ansible_ssh_host_key_checking":
		return text
	}
	if literal {
		return value
	}
	return text
}

// Variables that set the same connection setting. Names the engine does not
// connect with (ansible_ssh_host, ansible_ssh_password) must not clear one.
var iniAliases = [][]string{
	{"ansible_host", "onigirazu_host"},
	{"ansible_port", "ansible_ssh_port", "onigirazu_port"},
	{"ansible_user", "ansible_ssh_user", "onigirazu_user"},
	{"ansible_password", "ansible_ssh_pass", "onigirazu_password"},
	{"ansible_become_password", "ansible_become_pass", "ansible_sudo_pass", "onigirazu_become_password"},
	{"ansible_ssh_private_key_file", "ansible_private_key_file", "onigirazu_ssh_private_key_file"},
}

func hasPort(vars map[string]any) bool {
	return slices.ContainsFunc(iniAliases[1], func(name string) bool { return vars[name] != nil })
}

// replaceIniSettings drops what an earlier line of the host set under any name
// of a connection setting that this line gives, so the later line wins.
func replaceIniSettings(h *types.Host, words []string, port, user bool) {
	for i, names := range iniAliases {
		if !(i == 1 && port) && !(i == 2 && user) && !slices.ContainsFunc(words, func(word string) bool {
			key, _, ok := strings.Cut(word, "=")
			return ok && slices.Contains(names, key)
		}) {
			continue
		}
		for _, name := range names {
			delete(h.Vars, name)
		}
		switch i {
		case 0:
			h.Address = h.Name
		case 1:
			h.Port = 0
		case 2:
			h.User = ""
		case 3:
			h.Password = ""
		case 4:
			h.BecomePassword = ""
		case 5:
			h.KeyFile = ""
		}
	}
}

// Keep the original INI field mappings. Other variables are assigned by
// name, so a later line can update one without dropping the rest.
func addIniHosts(line string, group *types.Group, hosts map[string]*types.Host, home map[string]*types.Group, order *[]string) error {
	words, err := iniWords(line)
	if err != nil || len(words) == 0 {
		return err
	}
	spec := words[0]
	user, address, hasUser := strings.Cut(spec, "@")
	if hasUser {
		spec = address
	}
	names, port, err := expandHostPattern(spec, true)
	if err != nil {
		return err
	}
	for _, name := range names {
		h := hosts[name]
		if h != nil {
			replaceIniSettings(h, words[1:], port != 0 && !hostRange.MatchString(spec), hasUser)
		} else {
			h = &types.Host{Name: name, Address: name, Vars: map[string]any{}}
			hosts[name], home[name] = h, group
			*order = append(*order, name)
		}
		group.Hosts[name] = h
		if hasUser {
			h.User = user
		}
		if port != 0 && ((h.Port == 0 && !hasPort(h.Vars)) || !hostRange.MatchString(spec)) {
			h.Port = port
		}
		for _, word := range words[1:] {
			key, text, ok := strings.Cut(word, "=")
			if !ok {
				continue
			}
			if key == "ansible_ssh_port" && port != 0 {
				h.Port = 0 // it wins over the suffix
			}
			value := iniValue(key, text)
			switch key {
			case "ansible_host", "onigirazu_host":
				h.Address = fmt.Sprint(value)
			case "ansible_port", "onigirazu_port":
				delete(h.Vars, "ansible_port") // a later line replaces either spelling
				delete(h.Vars, "onigirazu_port")
				if n, err := strconv.Atoi(fmt.Sprint(value)); err == nil && n > 0 {
					h.Port = n
				} else {
					h.Port = 0 // such as a template
					h.Vars[key] = value
				}
			case "ansible_user", "onigirazu_user":
				h.User = fmt.Sprint(value)
			case "ansible_ssh_private_key_file", "onigirazu_ssh_private_key_file":
				h.KeyFile = fmt.Sprint(value)
			case "ansible_password", "onigirazu_password":
				h.Password = fmt.Sprint(value)
			case "ansible_become_password", "ansible_become_pass", "onigirazu_become_password":
				h.BecomePassword = fmt.Sprint(value)
			default:
				h.Vars[key] = value
			}
		}
	}
	return nil
}

func (p *InventoryParser) parseIniInventory(data []byte) (*types.Inventory, error) {
	inv := &types.Inventory{Groups: map[string]*types.Group{}}
	group := func(name string) *types.Group {
		if inv.Groups[name] == nil {
			inv.Groups[name] = &types.Group{Name: name, Hosts: map[string]*types.Host{}, Children: []string{}, Vars: map[string]any{}}
		}
		return inv.Groups[name]
	}
	var current *types.Group
	var section string
	hosts := map[string]*types.Host{}
	home := map[string]*types.Group{} // the first group of each host
	var order []string
	seen := map[string]bool{} // child groups already listed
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
			if net.ParseIP(header[1:len(header)-1]) == nil {
				return nil, fmt.Errorf("INI line %d: unknown section type %q", lineNum, kind)
			}
		}
		if current == nil {
			current = group("ungrouped")
		}
		switch section {
		case "children":
			child, _, _ := strings.Cut(line, "#")
			child = strings.TrimSpace(child)
			if edge := current.Name + "\x00" + child; !seen[edge] {
				seen[edge] = true
				current.Children = append(current.Children, child)
			}
		case "vars":
			if key, value, ok := strings.Cut(line, "="); ok {
				key = strings.TrimSpace(key)
				current.Vars[key] = iniValue(key, strings.TrimSpace(value))
			}
		default:
			if err := addIniHosts(line, current, hosts, home, &order); err != nil {
				return nil, fmt.Errorf("INI line %d: %w", lineNum, err)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading INI inventory: %w", err)
	}
	for _, name := range order {
		h := hosts[name]
		h.ExplicitPort = h.Port != 0
		if h.Port == 0 {
			h.Vars["_original_port"] = 0
			h.Port = 22
		}
		inv.Hosts = append(inv.Hosts, *h)
	}
	// Merging sources writes into the variables of a host, which must not
	// reach its entries in other groups.
	for _, g := range inv.Groups {
		for name, h := range g.Hosts {
			if home[name] != g {
				entry := *h
				entry.Vars = maps.Clone(h.Vars)
				g.Hosts[name] = &entry
			}
		}
	}
	p.logger.Info("Parsed INI inventory: %d groups, %d hosts", len(inv.Groups), len(inv.Hosts))
	return inv, nil
}
