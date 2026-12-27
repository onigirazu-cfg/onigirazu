package parser

import (
	"bufio"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// The end of a section header with a comment after it.
var headerComment = regexp.MustCompile(`\]\s*#`)

// iniWords splits a host line into words. Quotes group text at the start of a
// word or of a value and are removed; inside a list or dict they stay. Anywhere
// else, or without a closing one, a quote is an ordinary character, and so is a
// backslash. An unquoted # starts a comment.
func iniWords(line string) []string {
	var words []string
	var word strings.Builder
	var quote byte
	started, keep := false, false
	valueAt := -1 // where the value of key=value starts in the word
	for i := 0; i < len(line); {
		r, size := utf8.DecodeRuneInString(line[i:])
		c := line[i]
		if quote == 0 && c == '#' {
			break
		}
		if quote == 0 && unicode.IsSpace(r) {
			if started {
				words = append(words, word.String())
				word.Reset()
			}
			started, valueAt = false, -1
			i += size
			continue
		}
		text := word.String()
		opens := !started || valueAt == len(text)
		nested := valueAt >= 0 && valueAt < len(text) && strings.IndexByte("[{(", text[valueAt]) >= 0 && strings.IndexByte("[{(,: ", text[len(text)-1]) >= 0
		started = true
		switch {
		case quote == '"' && c == '\\' && i+1 < len(line) && (line[i+1] == '"' || line[i+1] == '\\'):
			if keep {
				word.WriteByte(c)
			}
			i++
			word.WriteByte(line[i])
		case quote == 0 && (opens || nested) && (c == '\'' || c == '"') && quoteCloses(line[i+1:], c, nested):
			quote, keep = c, nested
			if keep {
				word.WriteByte(c)
			}
		case quote != 0 && c == quote:
			quote = 0
			if keep {
				word.WriteByte(c)
			}
		default:
			word.WriteString(line[i : i+size]) // bytes as they are, in any encoding
			if c == '=' && valueAt < 0 {
				valueAt = word.Len()
			}
		}
		i += size
	}
	if started {
		words = append(words, word.String())
	}
	return words
}

// quoteCloses tells whether a quote ends in the rest of the line. Around a whole
// word or value it must also end there: 'a b' does, 'ab c=d'e does not.
func quoteCloses(rest string, quote byte, nested bool) bool {
	for i := 0; i < len(rest); i++ {
		if quote == '"' && rest[i] == '\\' && i+1 < len(rest) && (rest[i+1] == '"' || rest[i+1] == '\\') {
			i++
			continue
		}
		if rest[i] == quote {
			r, _ := utf8.DecodeRuneInString(rest[i+1:])
			return nested || i+1 == len(rest) || r == '#' || unicode.IsSpace(r)
		}
	}
	return false
}

// Values that name a secret, a login, a file or an address are used as text:
// 1.10 is a password, not the number 1.1. So are the switches of host key
// checking, where 1.0 must not become the 1 that turns it off.
func iniText(key string) bool {
	key = strings.ToLower(key)
	for _, part := range []string{"pass", "secret", "token", "credential", "key", "user", "login", "path", "pwd"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	for _, end := range []string{"_file", "host", "address", "_args", "pin", "dir", "name"} {
		if strings.HasSuffix(key, end) {
			return true
		}
	}
	return false
}

func iniValue(key, text string, comments bool) any {
	if iniText(key) {
		// host lines are already unquoted, :vars are not
		if comments && text != "" && (text[0] == '\'' || text[0] == '"') {
			if inner, rest, closed := strings.Cut(text[1:], text[:1]); closed {
				if rest = strings.TrimSpace(rest); rest == "" || rest[0] == '#' {
					return inner
				}
			}
		}
		return text
	}
	if !comments && text != strings.TrimSpace(text) {
		return text // quoted together with its spaces
	}
	if value, literal := expression.PythonLiteral(text, comments); literal {
		return value
	}
	return text
}

// parseIniHostLine parses a single host line from INI format
func (p *InventoryParser) parseIniHostLine(line string, lineNum int) *types.Host {
	words := iniWords(line)
	if len(words) == 0 {
		return nil
	}
	name, user, port := words[0], "", 22
	if before, after, ok := strings.Cut(name, "@"); ok {
		user, name = before, after
	}
	if before, after, ok := strings.Cut(name, ":"); ok && !strings.Contains(name, "://") {
		name = before
		if _, err := fmt.Sscanf(after, "%d", &port); err != nil {
			p.logger.Warn("Invalid port in line %d: %s, using default 22", lineNum, words[0])
			port = 22
		}
	}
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
	return h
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
		header := line
		if m := headerComment.FindStringIndex(line); m != nil {
			header = line[:m[0]+1]
		}
		if strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]") {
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
			current.Children = append(current.Children, line)
		case "vars":
			if key, value, ok := strings.Cut(line, "="); ok {
				key = strings.TrimSpace(key)
				current.Vars[key] = iniValue(key, strings.TrimSpace(value), true)
			}
		default:
			if host := p.parseIniHostLine(line, lineNum); host != nil {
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
