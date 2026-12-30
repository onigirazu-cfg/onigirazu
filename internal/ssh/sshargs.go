package ssh

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// sshOptions are the options of ansible_ssh_common_args / ansible_ssh_extra_args
// that onigirazu uses; others are ignored
type sshOptions struct {
	ConnectTimeout time.Duration
	ProxyJump      string // [user@]host[:port][,...], as ssh -J
	ProxyCommand   string // %h, %p and %r are replaced
}

// parseSSHArgs reads -o Key=Value, -oKey=Value, -o "Key Value" and -J host
func parseSSHArgs(args string) sshOptions {
	var o sshOptions
	words := shellWords(args)
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "-J" && i+1 < len(words):
			i++
			o.ProxyJump = words[i]
			continue
		case strings.HasPrefix(w, "-J") && len(w) > 2:
			o.ProxyJump = w[2:]
			continue
		case w == "-o" && i+1 < len(words):
			i++
			w = words[i]
		case strings.HasPrefix(w, "-o"):
			w = w[2:]
		default:
			continue
		}
		key, value, ok := strings.Cut(w, "=")
		if !ok {
			key, value, _ = strings.Cut(w, " ")
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "connecttimeout":
			if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && n > 0 {
				o.ConnectTimeout = time.Duration(n) * time.Second
			}
		case "proxyjump":
			o.ProxyJump = strings.TrimSpace(value)
		case "proxycommand":
			o.ProxyCommand = strings.TrimSpace(value)
		}
	}
	if strings.EqualFold(o.ProxyJump, "none") {
		o.ProxyJump = ""
	}
	if strings.EqualFold(o.ProxyCommand, "none") {
		o.ProxyCommand = ""
	}
	return o
}

var proxyCommandOption = regexp.MustCompile(`(?i)^(-[a-z0-9]*o)?\s*ProxyCommand[\s=]`)

// DisablesHostKeyCheck tells whether the SSH arguments of a host turn its host
// key check off. An option inside a ProxyCommand is for the bastion only.
func DisablesHostKeyCheck(args string) bool {
	const option = "StrictHostKeyChecking=no"
	if !strings.Contains(args, option) {
		return false
	}
	for _, w := range shellWords(args) {
		if !strings.Contains(w, option) || proxyCommandOption.MatchString(w) {
			continue
		}
		// a proxy command further inside: several options in one pair of quotes
		if w == args || !strings.Contains(strings.ToLower(w), "proxycommand") || DisablesHostKeyCheck(w) {
			return true
		}
	}
	return false
}

// shellWords splits as shlex.split of Python, which Ansible uses: quotes group,
// a backslash escapes any character outside quotes and only " and \ inside
// double quotes. An unclosed quote and a last backslash are kept, not refused.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	inWord := false
	var quote rune
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		escapes := r == '\\' && quote != '\'' && i+1 < len(runes) &&
			(quote == 0 || runes[i+1] == '"' || runes[i+1] == '\\')
		switch {
		case escapes:
			i++
			cur.WriteRune(runes[i])
			inWord = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}
