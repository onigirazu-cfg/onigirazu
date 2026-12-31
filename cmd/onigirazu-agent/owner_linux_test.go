package main

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// A login that cannot keep the group of its file still writes it, but not
// when the group was asked for.
func TestWriteForeignGroup(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	const login, foreign = 65534, 12345
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	for _, err := range []error{os.WriteFile(p, []byte("old"), 0o640), os.Chmod(filepath.Dir(dir), 0o755), os.Chown(dir, login, login), os.Chown(p, login, foreign)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		head, content string
		gid           uint32
	}{{"- - 12345", "old", foreign}, {"2750 - -", "new", login}} {
		done := make(chan error)
		go func() {
			runtime.LockOSThread() // the thread ends with the goroutine
			_, _, _ = syscall.RawSyscall(syscall.SYS_SETFSGID, login, 0, 0)
			_, _, _ = syscall.RawSyscall(syscall.SYS_SETFSUID, login, 0, 0)
			done <- writeFile([]byte(tt.head + "\n" + p + "\nnew"))
		}()
		if err := <-done; (err != nil) != (tt.content == "old") {
			t.Fatalf("%s: %v", tt.head, err)
		}
		b, _ := os.ReadFile(p)
		st, _ := os.Stat(p)
		if gid := st.Sys().(*syscall.Stat_t).Gid; string(b) != tt.content || gid != tt.gid {
			t.Errorf("%s: %q group %d", tt.head, b, gid)
		}
		if tt.content == "new" && st.Mode() != 0o750|os.ModeSetgid {
			t.Errorf("mode %v", st.Mode())
		}
	}
}
