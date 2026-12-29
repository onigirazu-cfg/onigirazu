package types

import "slices"

// ConnectionNames lists aliases from strongest to weakest for each setting.
var ConnectionNames = map[string][]string{
	"ansible_host":                 {"onigirazu_host", "ansible_ssh_host", "ansible_host"},
	"ansible_port":                 {"onigirazu_port", "ansible_ssh_port", "ansible_port"},
	"ansible_user":                 {"onigirazu_user", "ansible_ssh_user", "ansible_user"},
	"ansible_password":             {"onigirazu_password", "ansible_ssh_password", "ansible_ssh_pass", "ansible_password"},
	"ansible_ssh_private_key_file": {"onigirazu_ssh_private_key_file", "ansible_ssh_private_key_file", "ansible_private_key_file"},
	"ansible_become_password":      {"onigirazu_become_password", "ansible_sudo_pass", "ansible_become_pass", "ansible_become_password"},
}

// LoginInName is the key in Host.HostLine of the login in an INI host name
// (deploy@app): it wins over the groups and loses to any name the host sets.
const LoginInName = "@"

// ConnectionSetting returns the canonical name and priority of an alias.
func ConnectionSetting(name string) (string, int) {
	for setting, names := range ConnectionNames {
		if i := slices.Index(names, name); i >= 0 {
			return setting, i
		}
	}
	return "", -1
}
