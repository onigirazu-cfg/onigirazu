package inventory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNetboxInventory(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token secret" {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/api/dcim/devices/" && q.Get("offset") == "":
			if q.Get("status") != "active" || q.Get("site") != "example-site" {
				t.Errorf("filters: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"next": "` + srv.URL + `/api/dcim/devices/?offset=1", "results": [
			  {"id": 1, "name": "sw1", "site": {"slug": "example-site"}, "role": {"slug": "switch"}, "platform": {"slug": "nxos"},
			   "status": {"value": "active"}, "primary_ip4": {"address": "192.0.2.1/24"}, "device_type": {"model": "N9K"},
			   "serial": "ABC", "tags": [{"slug": "core"}, {"slug": "managed"}], "custom_fields": {"rack_unit": 3}}]}`))
		case r.URL.Path == "/api/dcim/devices/":
			_, _ = w.Write([]byte(`{"next": null, "results": [
			  {"id": 2, "name": "noip", "site": {"slug": "example-site"}, "role": {"slug": "server"}, "status": {"value": "active"}, "tags": []}]}`))
		case r.URL.Path == "/api/virtualization/virtual-machines/":
			_, _ = w.Write([]byte(`{"next": null, "results": [
			  {"id": 7, "name": "vm1", "site": {"slug": "example-site"}, "role": {"slug": "server"}, "cluster": {"name": "RED"},
			   "status": {"value": "active"}, "primary_ip4": {"address": "192.0.2.7/24"}, "primary_ip6": {"address": "2001:db8::7/64"}, "tags": [{"slug": "managed"}]}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	t.Setenv("NETBOX_TOKEN", "secret")
	cfg := map[string]interface{}{"plugin": "netbox", "url": srv.URL + "/", "token": "${NETBOX_TOKEN}",
		"filters": map[string]interface{}{"site": "example-site"}, "group_by": []interface{}{"site", "role", "tags", "type"}}
	out, err := loadNetboxInventory(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	var inv map[string]interface{}
	if err := json.Unmarshal(out, &inv); err != nil {
		t.Fatal(err)
	}
	hostvars := inv["_meta"].(map[string]interface{})["hostvars"].(map[string]interface{})
	sw1 := hostvars["sw1"].(map[string]interface{})
	if sw1["ansible_host"] != "192.0.2.1" || sw1["netbox_device_type"] != "N9K" || sw1["netbox_serial"] != "ABC" {
		t.Errorf("sw1: %v", sw1)
	}
	vm1 := hostvars["vm1"].(map[string]interface{})
	if vm1["ansible_host"] != "192.0.2.7" || vm1["netbox_primary_ip6"] != "2001:db8::7" || vm1["netbox_cluster"] != "RED" || vm1["netbox_type"] != "virtual_machine" {
		t.Errorf("vm1: %v", vm1)
	}
	if _, ok := hostvars["noip"].(map[string]interface{})["ansible_host"]; ok {
		t.Error("a device without a primary IP keeps its name as the address")
	}
	hosts := func(g string) string {
		m, _ := inv[g].(map[string]interface{})
		b, _ := json.Marshal(m["hosts"])
		return string(b)
	}
	for g, want := range map[string]string{"all": `["noip","sw1","vm1"]`, "site_example_site": `["noip","sw1","vm1"]`, "role_switch": `["sw1"]`,
		"tag_managed": `["sw1","vm1"]`, "tag_core": `["sw1"]`, "device": `["noip","sw1"]`, "virtual_machine": `["vm1"]`} {
		if hosts(g) != want {
			t.Errorf("group %s: %s, want %s", g, hosts(g), want)
		}
	}
	// a bad token is an error, not an empty inventory
	t.Setenv("NETBOX_TOKEN", "wrong")
	if _, err := loadNetboxInventory(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("expected HTTP 403, got %v", err)
	}
}

func TestPluginConfigAndHelpers(t *testing.T) {
	name, cfg, err := pluginConfig([]byte("plugin: netbox\nurl: https://netbox.example.com\n"))
	if err != nil || name != "netbox" || cfg["url"] != "https://netbox.example.com" {
		t.Fatalf("%q %v %v", name, cfg, err)
	}
	if name, _, err := pluginConfig([]byte("all:\n  hosts:\n    h1:\n")); err != nil || name != "" {
		t.Fatalf("plain inventory: %q %v", name, err)
	}
	if _, _, err := pluginConfig([]byte("plugin: nope\n")); err == nil {
		t.Fatal("unknown plugin must be an error")
	}
	t.Setenv("T_SECRET", "s3")
	for in, want := range map[string]string{"${T_SECRET}": "s3", "env:T_SECRET": "s3", "plain": "plain", "": "s3"} {
		if got := secretArg(map[string]interface{}{"token": in}, "token", "T_SECRET"); got != want {
			t.Errorf("secretArg(%q) = %q", in, got)
		}
	}
	if groupName("Fra 1 / Rack-A") != "fra_1_rack_a" {
		t.Errorf("groupName: %q", groupName("Fra 1 / Rack-A"))
	}
}

func TestNetboxOOBInventory(t *testing.T) {
	for _, hostFrom := range []string{"oob_ip", "primary_ip", "name"} {
		t.Run(hostFrom, func(t *testing.T) {
			vmCalls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/dcim/devices/":
					_, _ = w.Write([]byte(`{"results": [
						{"name": "server1", "primary_ip4": {"address": "192.0.2.1/24"}, "oob_ip": {"address": "192.0.2.10/24"}, "device_type": {"slug": "example-model", "manufacturer": {"slug": "hpe", "name": "HPE"}}},
						{"name": "server2", "primary_ip6": {"address": "2001:db8::2/64"}, "oob_ip": {"address": "2001:db8::10/64"}, "device_type": {"manufacturer": {"name": "Example Manufacturer"}}},
						{"name": "no-oob", "primary_ip4": {"address": "192.0.2.3/24"}, "oob_ip": null},
						{"name": "missing-oob", "primary_ip4": {"address": "192.0.2.4/24"}}
					]}`))
				case "/api/virtualization/virtual-machines/":
					vmCalls++
					_, _ = w.Write([]byte(`{"results": [{"name": "vm1", "primary_ip4": {"address": "192.0.2.7/24"}}]}`))
				default:
					t.Errorf("unexpected endpoint: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			out, err := loadNetboxInventory(context.Background(), map[string]interface{}{
				"url": srv.URL, "token": "secret", "ansible_host": hostFrom,
				"group_by": []interface{}{"manufacturer"},
			})
			if err != nil {
				t.Fatal(err)
			}
			var inv struct {
				Meta struct {
					Hostvars map[string]map[string]interface{} `json:"hostvars"`
				} `json:"_meta"`
				Manufacturer struct {
					Hosts []string `json:"hosts"`
				} `json:"manufacturer_hpe"`
			}
			if err := json.Unmarshal(out, &inv); err != nil {
				t.Fatal(err)
			}
			hosts := inv.Meta.Hostvars
			for name, want := range map[string]string{"server1": "192.0.2.10", "server2": "2001:db8::10"} {
				if hosts[name]["netbox_oob_ip"] != want {
					t.Errorf("%s OOB IP: %v, want %s", name, hosts[name], want)
				}
				if hostFrom == "oob_ip" && hosts[name]["ansible_host"] != want {
					t.Errorf("%s ansible_host: %v, want %s", name, hosts[name], want)
				}
			}
			if hosts["server1"]["netbox_manufacturer"] != "hpe" || hosts["server2"]["netbox_manufacturer"] != "Example Manufacturer" {
				t.Errorf("manufacturer variables: %v", hosts)
			}
			if len(inv.Manufacturer.Hosts) != 1 || inv.Manufacturer.Hosts[0] != "server1" {
				t.Errorf("manufacturer group: %v", inv.Manufacturer.Hosts)
			}
			if hostFrom == "oob_ip" {
				if vmCalls != 0 || len(hosts) != 2 {
					t.Errorf("OOB inventory: VM calls=%d, hosts=%v", vmCalls, hosts)
				}
				for _, name := range []string{"no-oob", "missing-oob", "vm1"} {
					if _, ok := hosts[name]; ok {
						t.Errorf("%s should be skipped", name)
					}
				}
			} else {
				if vmCalls != 1 || len(hosts) != 5 {
					t.Fatalf("inventory: VM calls=%d, hosts=%v", vmCalls, hosts)
				}
				if _, ok := hosts["vm1"]["netbox_oob_ip"]; ok {
					t.Error("VM should not have netbox_oob_ip")
				}
				if _, ok := hosts["vm1"]["netbox_manufacturer"]; ok {
					t.Error("VM should not have netbox_manufacturer")
				}
				for _, name := range []string{"no-oob", "missing-oob"} {
					if hosts[name]["netbox_oob_ip"] != "" {
						t.Errorf("%s OOB IP should be empty: %v", name, hosts[name])
					}
				}
				if hostFrom == "primary_ip" {
					if hosts["server1"]["ansible_host"] != "192.0.2.1" || hosts["server2"]["ansible_host"] != "2001:db8::2" || hosts["no-oob"]["ansible_host"] != "192.0.2.3" {
						t.Errorf("primary addresses: %v", hosts)
					}
				} else {
					for name, vars := range hosts {
						if _, ok := vars["ansible_host"]; ok {
							t.Errorf("name mode should omit ansible_host for %s", name)
						}
					}
				}
			}
		})
	}
}

func TestNetboxFilters(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if got := q["status"]; len(got) != 2 || got[0] != "active" || got[1] != "staged" {
			t.Errorf("status filter: %v", got)
		}
		if q.Get("manufacturer") != "hpe" || q.Get("device_type") != "example-model" || q.Get("site") != "example-site" || q.Get("limit") != "500" {
			t.Errorf("filters: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"results": []}`))
	}))
	defer srv.Close()
	_, cfg, err := pluginConfig([]byte(`plugin: netbox
filters:
  manufacturer: hpe
  device_type: example-model
  site: example-site
  status: [active, staged]
virtual_machines: false
`))
	if err != nil {
		t.Fatal(err)
	}
	cfg["url"], cfg["token"] = srv.URL, "secret"
	if _, err := loadNetboxInventory(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	cfg["filters"].(map[string]interface{})["unknown_filter"] = "value"
	if _, err := loadNetboxInventory(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), `unknown filter key "unknown_filter"`) {
		t.Errorf("expected unknown filter error, got %v", err)
	}
	if calls != 1 {
		t.Errorf("expected one request, got %d", calls)
	}
}

func TestNetboxTokenHeaders(t *testing.T) {
	for _, tc := range []struct{ token, header string }{
		{"nbt_example.secret", "Bearer nbt_example.secret"},
		{"legacy-token", "Token legacy-token"},
	} {
		t.Run(tc.token, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != tc.header {
					t.Errorf("Authorization = %q, want %q", got, tc.header)
				}
				_, _ = w.Write([]byte(`{"results": []}`))
			}))
			defer srv.Close()
			if _, err := loadNetboxInventory(context.Background(), map[string]interface{}{
				"url": srv.URL, "token": tc.token, "virtual_machines": false,
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNetboxDeviceOnlyFiltersSkipVMs(t *testing.T) {
	vmCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/virtualization/virtual-machines/" {
			vmCalls++
		}
		_, _ = w.Write([]byte(`{"results": []}`))
	}))
	defer srv.Close()
	for _, filter := range []string{"manufacturer: hpe", "device_type: example-model"} {
		_, cfg, err := pluginConfig([]byte("plugin: netbox\nfilters:\n  " + filter + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		cfg["url"], cfg["token"] = srv.URL, "secret"
		if _, err := loadNetboxInventory(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	if vmCalls != 0 {
		t.Errorf("device-only filters must not query VMs, got %d VM requests", vmCalls)
	}
}
