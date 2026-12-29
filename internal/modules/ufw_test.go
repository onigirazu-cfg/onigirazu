package modules

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestUfwAbsentDelete(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ufw"), []byte("#!/bin/sh\n[ \"$1\" = --dry-run ] || exit 1\necho ':ufw-user-input - [0:0]'\necho ':ufw6-user-input - [0:0]'\necho 'Rules updated'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// Isolate the simulated rule files from any local ufw installation.
	if err := os.WriteFile(filepath.Join(dir, "grep"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	r, err := NewUfwModule().Execute(context.Background(), types.Host{Name: "localhost", Address: "127.0.0.1"}, map[string]interface{}{"rule": "allow", "delete": true, "port": "1234", "_check_mode": true})
	if err != nil || !r.Success || r.Changed {
		t.Fatalf("changed=%v: %v %s", r.Changed, err, r.Error)
	}
}

func TestUfwDryRun(t *testing.T) {
	const v4 = "### tuple ### allow tcp 22 0.0.0.0/0 any 192.0.2.1 in\n"
	const v6 = "### tuple ### allow tcp 22 ::/0 any 2001:db8::1 in\n"
	const h4 = ":ufw-user-input - [0:0]\n"
	const h6 = ":ufw6-user-input - [0:0]\n"
	const limit = "### tuple ### limit tcp 2222 0.0.0.0/0 any 0.0.0.0/0 in\n"
	for _, tc := range []struct {
		current, dry string
		want         bool
	}{
		{v4 + v6, h4 + v4 + "COMMIT\n" + h6 + v6 + "Rules updated", false},
		{v4 + v6, "Skipping adding existing rule", false},
		{v4 + v6, "Skipping adding existing rule\nSkipping adding existing rule (v6)", false},
		{v4 + v6, h4 + v4, false},
		{v4 + v6, h6 + v6, false},
		{v4, h4 + "Rules updated", true},
		{v4, "Skipping adding existing rule\n" + h6 + v6, true},
		{v4 + v6, h4 + v4 + h6, true},
		{"", h6 + v6, true},
		{v4 + v6, h4 + v4 + "Rules updated", false},
		{v4 + v6, h6 + "Rules updated", true},
		{v4 + v6, "Rules updated", false},
		{v4, h4 + v4 + limit + "Rules updated\nSkipping unsupported IPv6 'limit' rule", true},
	} {
		if got := ufwDryChanged(tc.current, tc.dry); got != tc.want {
			t.Errorf("current=%q dry=%q changed=%v", tc.current, tc.dry, got)
		}
	}
}
