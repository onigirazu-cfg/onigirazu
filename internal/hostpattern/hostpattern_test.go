package hostpattern

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSelect(t *testing.T) {
	all := []string{"web1", "web2", "web3", "db1", "weba", "webb", "aabb", "app[0]", "127.0.0.1:2222", "2001:db8::1"}
	inv := Inventory{Hosts: all, Groups: map[string][]string{
		"all": all, "web": all[:3], "db": all[1:4], "edge": all[3:4], "zone:one": all[:1],
	}}
	for _, tc := range []struct{ pattern, want string }{
		{"web:&db", "web2 web3"},
		{"&db", "web2 web3 db1"},
		{"!web3", "web1 web2 db1 weba webb aabb app[0] 127.0.0.1:2222 2001:db8::1"},
		{"!web3:web", "web1 web2"},
		{"web:&db:!web3", "web2"},
		{"&web:db,web1:!web2", "web3 web1"},
		{"db:web,web2", "web2 web3 db1 web1"},
		{"web:!db,db1", "web1"},
		{"web1 db1", "web1 db1"},
		{"web[0]", "web1"},
		{"web[-1]", "web3"},
		{"web[1:]", "web2 web3"},
		{"web[0-1]", "web1 web2"},
		{"web[0:2]", "web1 web2 web3"},
		{"app[0]", "app[0]"},
		{"web[ab]", "weba webb"},
		{"web[!ab]", "web1 web2 web3"},
		{"web?", "web1 web2 web3 weba webb"},
		{"*a*b*", "aabb"},
		{"ed*", "db1"},
		{"we*", "web1 web2 web3 weba webb"},
		{"WE*", ""},
		{"~(web|db)\\d", "web1 web2 web3 db1"},
		{"~b", ""},
		{"~edge$", "db1"},
		{"~web[12]:db1", "web1 web2 db1"},
		{"web:&~web[23]:!~web3", "web2"},
		{"web[1:2] db1", "web2 web3 db1"},
		{"missing", ""},
		{"127.0.0.1:2222", "127.0.0.1:2222"},
		{"all,&2001:db8::1", "2001:db8::1"},
		{"zone:one", "web1"},
		{"~web[1 2]", "web1 web2"},
		{"~web1:db1", "web1 db1"},
		{"all,!127.0.0.1:2222,&2001:db8::1", "2001:db8::1"},
		{"web[1:9]", "web2 web3"},
		{"web[2:1]", ""},
		{"a*", "aabb app[0]"},
		{"web1,~^2001:db8::1$", "web1 2001:db8::1"},
		{"web[1-3]:!web[^1]", "web2 web3"},
		{"edge[5:9]", ""},
		{"db:!missing[:!web3", "web2 db1"},
		{"web:!a*", "web1 web2 web3"},
		{"~[ad]", "web2 web3 db1 aabb app[0]"},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			got, err := Select(tc.pattern, inv)
			if err != nil || !slices.Equal(got, strings.Fields(tc.want)) {
				t.Fatalf("got %v, %v, want %s", got, err, tc.want)
			}
		})
	}
}

func TestInvalidRegex(t *testing.T) {
	inv := Inventory{Hosts: []string{"web1"}, Groups: map[string][]string{"all": {"web1"}}}
	for _, pattern := range []string{"~[", "all:!~[", "missing:&~["} {
		got, err := Select(pattern, inv)
		if err == nil || !strings.Contains(err.Error(), "~[") || len(got) != 0 {
			t.Errorf("%s: got %v, %v, want an error naming ~[", pattern, got, err)
		}
	}
}

func TestDottedGroupAndHost(t *testing.T) {
	inv := Inventory{Hosts: []string{"web1", "db.example.com"}, Groups: map[string][]string{"db.example.com": {"web1"}}}
	got, err := Select("db.example.com", inv)
	if err != nil || !slices.Equal(got, []string{"web1"}) { // the group, also in a longer pattern
		t.Fatalf("got %v, %v, want web1", got, err)
	}
}

func TestSelectErrors(t *testing.T) {
	inv := Inventory{Hosts: []string{"web1"}, Groups: map[string][]string{"all": {"web1"}, "web": {"web1"}, "none": nil}}
	for _, pattern := range []string{"web[9]", "web[12]", "all:!web[9]", "all:!web[-2]", "~["} {
		_, err := Select(pattern, inv)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", pattern, err)
		}
	}
	if got, err := Select("none[0]", inv); err != nil || len(got) != 0 {
		t.Errorf("none[0]: %v, %v", got, err)
	}
}

func TestGlob(t *testing.T) {
	for _, tc := range []struct {
		pattern, name string
		want          bool
	}{
		{"zone*", "zone/node", true}, {"web[a-]", "weba", true}, {"web[a-]", "web-", true}, {"web[!a-c]", "webb", false},
		{"web[^1]", "web1", true}, {"web[]x]", "web]", true}, {"web[", "web[", true}, {"web[!", "web[!", true},
		{"web[!]", "web[!]", true}, {"w.b", "web", false}, {`w\*`, `w\x`, true}, {"web?", "web12", false}, {"web[z-a]", "webz", false},
		{"Web*", "web1", false}, {"*", "", true}, {"n?", "n\u00e9", true}, {"web[0-9][0-9]", "web12", true},
		{"web[z-a0-9]", "web1", true}, {"web[z-a0-9]", "webz", false}, {"web[!z-a]", "webq", true}, {"web[a-c-e]", "web-", true},
	} {
		if got := Glob(tc.pattern, tc.name); got != tc.want {
			t.Errorf("%s with %s: %v", tc.pattern, tc.name, got)
		}
	}
}

func TestExcludeWithBackwardRange(t *testing.T) {
	got, err := Select("all:!web[z-a0-9]", Inventory{
		Hosts: []string{"web1", "db1"}, Groups: map[string][]string{"all": {"web1", "db1"}},
	})
	if err != nil || len(got) != 1 || got[0] != "db1" {
		t.Errorf("hosts %v, error %v", got, err)
	}
}
