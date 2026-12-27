package parser

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"unicode"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// iniWords splits a host line into words. Quotes group text at the start of a
// word or of a value and are removed; inside a list or dict they stay. Anywhere
// else, or without a closing one, a quote is an ordinary character, and so is a
// backslash. An unquoted # starts a comment.
func iniWords(line string) []string {
	var words []string
	var word []rune
	var quote rune
	keep, started, value := false, false, false
	text := []rune(line)
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote == 0 && c == '#' {
			break
		}
		if quote == 0 && unicode.IsSpace(c) {
			if started {
				words = append(words, string(word))
			}
			word, started, value = nil, false, false
			continue
		}
		var last rune
		if len(word) > 0 {
			last = word[len(word)-1]
		}
		opens := !started || (last == '=' && !value)
		nested := value && strings.ContainsRune("[{(,:", last)
		value = value || last == '='
		started = true
		switch {
		case quote == '"' && c == '\\' && i+1 < len(text) && (text[i+1] == '"' || text[i+1] == '\\'):
			if keep {
				word = append(word, c)
			}
			i++
			word = append(word, text[i])
		case quote == 0 && (opens || nested) && (c == '\'' || c == '"') && slices.Contains(text[i+1:], c):
			quote, keep = c, nested
			if keep {
				word = append(word, c)
			}
		case quote != 0 && c == quote:
			quote = 0
			if keep {
				word = append(word, c)
			}
		default:
			word = append(word, c)
		}
	}
	if started {
		words = append(words, string(word))
	}
	return words
}

// iniName drops the comment after a section header or a child group. A # inside
// the name belongs to it.
func iniName(line string) string {
	for i, c := range line {
		if c == '#' && i > 0 && (line[i-1] == ' ' || line[i-1] == '\t') {
			return strings.TrimSpace(line[:i])
		}
	}
	return line
}

// Values that name a secret, a login, a file or an address are used as text:
// 1.10 is a password, not the number 1.1. So are the switches of host key
// checking, where 1.0 must not become the 1 that turns it off.
func iniText(key string) bool {
	key = strings.ToLower(key)
	for _, part := range []string{"pass", "secret", "token", "credential", "key", "user", "login", "path"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	for _, end := range []string{"_file", "host", "address", "_args"} {
		if strings.HasSuffix(key, end) {
			return true
		}
	}
	return false
}

func iniValue(key, text string, comments bool) any {
	if !comments && iniText(key) {
		return text // the line is already unquoted
	}
	value, literal := expression.PythonLiteral(text, comments)
	if str, ok := value.(string); literal && ok {
		return str
	}
	if literal && !iniText(key) {
		return value
	}
	return text
}

// parseIniHostLine parses a single host line, which names several hosts when
// it has a range.
func (p *InventoryParser) parseIniHostLine(line string, lineNum int) []*types.Host {
	words := iniWords(line)
	if len(words) == 0 {
		return nil
	}
	spec := words[0]
	user, address, hasUser := strings.Cut(spec, "@")
	if hasUser {
		spec = address
	} else {
		user = ""
	}
	names, port, err := expandHostPattern(spec, true)
	if errors.Is(err, errHostPort) {
		name, text, _ := strings.Cut(spec, ":")
		names = []string{name}
		if hostRange.MatchString(spec) || strings.HasPrefix(spec, "[") {
			i := strings.LastIndexByte(spec, ':')
			text = spec[i+1:]
			if names, _, err = expandHostPattern(spec[:i], true); err != nil {
				names = []string{spec[:i]}
			}
		}
		if _, err := fmt.Sscanf(text, "%d", &port); err != nil {
			p.logger.Warn("Invalid port in line %d: %s, using default 22", lineNum, spec)
			port = 22
		}
	} else if err != nil {
		p.logger.Warn("Invalid host range in line %d: %v", lineNum, err)
		names, port = []string{spec}, 22
	} else if port == 0 {
		port = 22
	}
	hosts := make([]*types.Host, 0, len(names))
	for _, name := range names {
		h := &types.Host{Name: name, Address: name, Port: port, User: user, Vars: map[string]any{}}
		for _, word := range words[1:] {
			key, text, ok := strings.Cut(word, "=")
			if !ok {
				continue
			}
			switch key {
			case "ansible_host", "onigirazu_host":
				h.Address = text
			case "ansible_port", "onigirazu_port":
				var n int
				if _, err := fmt.Sscanf(text, "%d", &n); err == nil {
					h.Port = n
				}
			case "ansible_user", "onigirazu_user":
				h.User = text
			case "ansible_ssh_private_key_file", "onigirazu_ssh_private_key_file":
				h.KeyFile = text
			case "ansible_password", "onigirazu_password":
				h.Password = text
				logger.Redact(text)
			case "ansible_become_password", "ansible_become_pass", "onigirazu_become_password":
				h.BecomePassword = text
				logger.Redact(text)
			default:
				h.Vars[key] = iniValue(key, text, false)
			}
		}
		hosts = append(hosts, h)
	}
	return hosts
}

// parseIniInventory parses INI/Ansible format inventory
func (p *InventoryParser) parseIniInventory(data []byte) (*types.Inventory, error) {
	inv := &types.Inventory{Groups: map[string]*types.Group{}, Hosts: []types.Host{}}
	group := func(name string) *types.Group {
		if inv.Groups[name] == nil {
			inv.Groups[name] = &types.Group{Name: name, Hosts: map[string]*types.Host{}, Children: []string{}, Vars: map[string]any{}}
		}
		return inv.Groups[name]
	}
	var current *types.Group
	var section string
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for lineNum := 1; scanner.Scan(); lineNum++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		header := iniName(line)
		if strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]") && !hostRange.MatchString(header) && (net.ParseIP(header[1:len(header)-1]) == nil || !strings.Contains(header, ":")) {
			name, kind, _ := strings.Cut(strings.Trim(header, "[]"), ":")
			if !slices.Contains([]string{"", "hosts", "children", "vars"}, kind) {
				p.logger.Warn("Unknown section type %q in line %d, reading it as hosts of %q", kind, lineNum, name)
			}
			current, section = group(name), kind
			continue
		}
		// hosts before any section are "ungrouped", as in Ansible
		if current == nil {
			current = group("ungrouped")
		}
		switch section {
		case "children":
			current.Children = append(current.Children, iniName(line))
		case "vars":
			if key, value, ok := strings.Cut(line, "="); ok {
				key = strings.TrimSpace(key)
				current.Vars[key] = iniValue(key, strings.TrimSpace(value), true)
			}
		default:
			for _, host := range p.parseIniHostLine(line, lineNum) {
				inv.Hosts = append(inv.Hosts, *host)
				current.Hosts[host.Name] = host
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading INI inventory: %w", err)
	}
	p.logger.Info("Parsed INI inventory: %d groups, %d hosts", len(inv.Groups), len(inv.Hosts))
	return inv, nil
}
