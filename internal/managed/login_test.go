package managed

import (
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/rollback"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestUndoKeepsPlayLogin(t *testing.T) {
	s := &State{}
	c := claim{connection: "ssh", user: "deploy", port: 2222, key: "k", res: types.ManagedResource{Type: "file", ID: "/tmp/f", Before: map[string]any{"path": "/tmp/f"}}}
	s.claim("example.com", c, time.Now())
	r := s.Resources[0]
	got, ok := rollback.ResourceFromResult(UndoResult(r), r.Host, 0)
	if !ok || got.Host != "example.com" || got.User != "deploy" || got.Port != 2222 || got.Connection != "ssh" || r.Moved {
		t.Errorf("%+v moved %v", got, r.Moved)
	}
	c.port = 2223
	if s.claim("example.com", c, time.Now()); !r.Moved {
		t.Error("another port may be another machine")
	}
}
