package ssh

import (
	"context"
	"strings"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestApplySSHConfig(t *testing.T) {
	cfg := map[string]string{"HostName": "10.9.9.9", "Port": "2222", "User": "deploy", "ProxyJump": "bastion"}
	get := func(alias, key string) string {
		if alias == "web1" {
			return cfg[key]
		}
		return ""
	}
	h := types.Host{Name: "web1", Address: "web1"}
	applySSHConfig(&h, get)
	if h.Address != "10.9.9.9" || h.Port != 2222 || h.User != "deploy" || h.SSHArgs != "-J bastion" {
		t.Errorf("alias filled from the config: %+v", h)
	}
	// the inventory wins where it says something
	h = types.Host{Name: "web1", Address: "192.168.1.5", Port: 22, User: "root", SSHArgs: "-o ProxyJump=other", Vars: map[string]interface{}{"ansible_port": 22}}
	applySSHConfig(&h, get)
	if h.Address != "192.168.1.5" || h.Port != 22 || h.User != "root" || h.SSHArgs != "-o ProxyJump=other" {
		t.Errorf("the inventory's values stay: %+v", h)
	}
	// an unknown alias changes nothing
	h = types.Host{Name: "other", Address: "other"}
	applySSHConfig(&h, get)
	if h.Address != "other" || h.Port != 0 {
		t.Errorf("unknown alias: %+v", h)
	}
}

// ansible_host may be the ssh config alias rather than the inventory name
func TestApplySSHConfigAliasInAddress(t *testing.T) {
	cfg := map[string]string{"edge1-alias/HostName": "192.0.2.53", "edge1-alias/Port": "2222", "edge1-alias/User": "deploy", "edge1-alias/ProxyJump": "cs"}
	get := func(alias, key string) string { return cfg[alias+"/"+key] }
	h := &types.Host{Name: "edge1", Address: "edge1-alias", Port: 22, Vars: map[string]interface{}{}}
	applySSHConfig(h, get)
	if h.Address != "192.0.2.53" || h.Port != 2222 || h.User != "deploy" || !strings.Contains(h.SSHArgs, "-J cs") {
		t.Errorf("alias in ansible_host: %+v", h)
	}
	ip := &types.Host{Name: "x", Address: "10.0.0.1", Port: 22, Vars: map[string]interface{}{}}
	applySSHConfig(ip, get)
	if ip.Address != "10.0.0.1" {
		t.Errorf("an IP is never an alias: %s", ip.Address)
	}
}

func TestApplySSHConfigAfterEmptyArgsTemplate(t *testing.T) {
	args, err := template.NewEngine().Render(context.Background(), "{{ '' if controller_on_lan else '-o ProxyJump=bastion' }}", map[string]interface{}{"controller_on_lan": true})
	if err != nil {
		t.Fatal(err)
	}
	if args != "" {
		t.Fatalf("rendered arguments = %q, want empty", args)
	}
	host := types.Host{Name: "target", Address: "192.0.2.10", SSHArgs: args}
	applySSHConfig(&host, func(alias, key string) string {
		if alias == "target" && key == "ProxyJump" {
			return "bastion"
		}
		return ""
	})
	if host.SSHArgs != "-J bastion" {
		t.Fatalf("SSHArgs = %q, want config ProxyJump", host.SSHArgs)
	}
}

func TestSSHConfigKeepsPortOfAnyName(t *testing.T) {
	get := func(_, key string) string { return map[string]string{"HostName": "192.0.2.1", "Port": "2200"}[key] }
	h := types.Host{Name: "app", Address: "app", Port: 22, Vars: map[string]interface{}{"ansible_ssh_port": 22}}
	applySSHConfig(&h, get)
	if h.Port != 22 {
		t.Errorf("ansible_ssh_port lost to the ssh config: %d", h.Port)
	}
}

func TestExplicitSSHPort22(t *testing.T) {
	h := types.Host{Name: "example.com", Port: 22, Vars: map[string]any{"_original_port": 0}}
	pool := &ConnectionPool{}
	key := pool.getConnectionKey(h)
	h.Vars["_original_port"] = 22
	if pool.getConnectionKey(h) == key {
		t.Fatal("explicit port shares a connection with the SSH config port")
	}
	applySSHConfig(&h, func(_, key string) string {
		if key == "Port" {
			return "2222"
		}
		return ""
	})
	if h.Port != 22 {
		t.Errorf("port = %d", h.Port)
	}
}
