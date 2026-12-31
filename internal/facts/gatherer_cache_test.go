package facts

import (
	"context"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestGathererUsesProvidedCache(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fc := cache.NewFactsCache(time.Hour)
			fc.Set("same-host", &cache.SystemFacts{Hostname: name})
			gatherer := NewGathererWithCache(fc)
			got, err := gatherer.GatherFacts(context.Background(), types.Host{Name: "same-host"})
			if err != nil {
				t.Fatal(err)
			}
			if got.Hostname != name {
				t.Fatalf("facts from another run: %+v", got)
			}
		})
	}
}

func TestGatherFactsSource(t *testing.T) {
	other := "other"
	h := types.Host{Name: "app", User: "deploy", Address: "192.0.2.10", Port: 5986,
		Vars: map[string]any{"ansible_connection": "winrm", "ansible_winrm_scheme": "invalid"}}
	fc := cache.NewFactsCache(time.Hour)
	g := NewGathererWithCache(fc)
	want := cache.FactSource{Connection: "winrm", Address: h.Address, Port: h.Port}
	for _, source := range []cache.FactSource{
		{Connection: "ssh", Address: h.Address, Port: h.Port},
		{Connection: "winrm", Address: "192.0.2.11", Port: h.Port},
		{Connection: "winrm", Address: h.Address, Port: h.Port, User: &other},
		factSource(h), want,
	} {
		fc.Set(h.Name, &cache.SystemFacts{Source: &source})
		_, err := g.GatherFacts(t.Context(), h)
		if (err == nil) != (source == want || source.User != nil && *source.User == h.User) {
			t.Errorf("source %+v: %v", source, err)
		}
	}
}
