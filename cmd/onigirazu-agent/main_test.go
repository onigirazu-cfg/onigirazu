package main

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type client struct {
	w io.Writer
	r *bufio.Reader
}

func (c *client) do(t *testing.T, mode, payload string) (string, string, int) {
	t.Helper()
	fmt.Fprintf(c.w, "%s %s\n", mode, base64.StdEncoding.EncodeToString([]byte(payload)))
	head, err := c.r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(head)
	if len(f) != 4 || f[0] != "ONIGIRAZU" {
		t.Fatalf("answer %q", head)
	}
	rc, _ := strconv.Atoi(f[1])
	no, _ := strconv.Atoi(f[2])
	ne, _ := strconv.Atoi(f[3])
	buf := make([]byte, no+ne)
	if _, err := io.ReadFull(c.r, buf); err != nil {
		t.Fatal(err)
	}
	return string(buf[:no]), string(buf[no:]), rc
}

func start(t *testing.T) *client {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	work := t.TempDir()
	go func() { _ = serve(inR, outW, work); outW.Close() }()
	t.Cleanup(func() { inW.Close() })
	c := &client{w: inW, r: bufio.NewReader(outR)}
	if ready, _ := c.r.ReadString('\n'); ready != "ONIGIRAZU-READY P W\n" {
		t.Fatalf("ready %q", ready)
	}
	return c
}

func TestCommands(t *testing.T) {
	c := start(t)
	o, e, rc := c.do(t, "S", "echo out; echo err >&2; exit 3")
	if o != "out\n" || e != "err\n" || rc != 3 {
		t.Errorf("S: %q %q %d", o, e, rc)
	}
	o, e, rc = c.do(t, "C", "echo out; echo err >&2")
	if o != "out\nerr\n" || e != "" || rc != 0 {
		t.Errorf("C: %q %q %d", o, e, rc)
	}
	// a background child keeps its output open: the answer does not wait
	start := time.Now()
	if _, _, rc := c.do(t, "S", "sleep 5 >/dev/null 2>&1 & echo started"); rc != 0 || time.Since(start) > 3*time.Second {
		t.Errorf("background: rc %d after %v", rc, time.Since(start))
	}
	if _, _, rc := c.do(t, "S", "kill -TERM $$"); rc != 128+15 {
		t.Errorf("signal: rc %d", rc)
	}
}

func TestProbe(t *testing.T) {
	c := start(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "f")
	if err := os.WriteFile(p, []byte("v1\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(p, 0o640)
	o, _, rc := c.do(t, "P", "100 "+p)
	f := strings.Fields(strings.SplitN(o, "\n", 2)[0])
	if rc != 0 || len(f) != 6 || f[0] != "file" || f[1] != "640" || f[4] != "3" || f[5] != "+" || !strings.Contains(o, "\nC:djEK\n") {
		t.Errorf("P: %q", o)
	}
	o, _, _ = c.do(t, "P", "2 "+p)
	if f := strings.Fields(strings.SplitN(o, "\n", 2)[0]); len(f) != 6 || len(f[5]) != 64 {
		t.Errorf("P over the limit: %q", o)
	}
	o, _, _ = c.do(t, "Q", "100\n"+p+"\n"+filepath.Join(dir, "none")+"\n"+dir)
	r := strings.Split(o, "\x1e\n")
	if len(r) != 4 || !strings.HasPrefix(r[0], "file 640 ") || r[1] != "absent\nR:"+base64.StdEncoding.EncodeToString([]byte(dir))+"\n" || !strings.HasPrefix(r[2], "directory ") || r[3] != "" {
		t.Errorf("Q: %q", o)
	}

	link := dir + "/current"
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"/missing", dir+"/broken"); err != nil {
		t.Fatal(err)
	}
	raw := dir + "/raw"
	target := "-it's here\xff"
	if err := os.Symlink(target, raw); err != nil {
		t.Fatal(err)
	}
	out, _, rc := c.do(t, "P", "100 "+raw)
	if rc != 0 || !strings.Contains(out, "\nL:"+base64.StdEncoding.EncodeToString([]byte(target))+"\nR:") {
		t.Errorf("link probe: %q", out)
	}
	cwd, err := os.Getwd()
	if err == nil {
		cwd, err = filepath.EvalSymlinks(cwd)
	}
	if err != nil {
		t.Fatal(err)
	}
	for name, parent := range map[string]string{
		"none": cwd, "new/f": cwd + "/new", ".": "",
		link + "///": "", link + "/.//": "", link + "/../": "", dir + "/broken/f": "",
		link + "/../f": filepath.Dir(dir), dir + "/none": dir,
		link + "/f": dir, link + "/none": dir, link + "/x/y/f": dir + "/x/y",
		link: dir, p: dir, link + "/current": dir, link + "/current/.": "",
	} {
		out, _, rc := c.do(t, "P", "100 "+name)
		_, line, _ := strings.Cut(out, "\nR:")
		want := ""
		if parent != "" {
			want = base64.StdEncoding.EncodeToString([]byte(parent)) + "\n"
		}
		if rc != 0 || line != want {
			t.Errorf("%s: %q, want parent %q", name, out, parent)
		}
	}
}

func TestBadPayload(t *testing.T) {
	c := start(t)
	fmt.Fprintf(c.w, "S !!!\n")
	if head, _ := c.r.ReadString('\n'); head != "ONIGIRAZU 255 0 0\n" {
		t.Errorf("answer %q", head)
	}
}

func TestProbeSpecialBits(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	ids := &names{users: map[uint32]string{}, groups: map[uint32]string{}}
	rec, err := probe(ids, 10, dir)
	if err != nil || !strings.HasPrefix(string(rec), "directory 1777 ") {
		t.Errorf("sticky directory: %q %v", rec, err)
	}
}

func TestGetent(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "getent"), []byte("#!/bin/sh\n[ \"$1 $2\" = 'group team' ] && echo 'team:x:4711:'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/bin:/usr/bin")
	want := errors.New("not found")
	if id, err := getent("group", "team", want); id != "4711" || err != nil {
		t.Errorf("%q %v", id, err)
	}
	if _, err := getent("group", "--", want); err != want {
		t.Errorf("%v", err)
	}
}

func TestWrite(t *testing.T) {
	c := start(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "deeper", "f")
	if _, e, rc := c.do(t, "W", "0640 - -\n"+p+"\nv1\n"); rc != 0 {
		t.Fatalf("new file: rc %d %s", rc, e)
	}
	if b, _ := os.ReadFile(p); string(b) != "v1\n" {
		t.Errorf("content %q", b)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode())
	}
	// "-" keeps the mode of the file it replaces
	if _, e, rc := c.do(t, "W", "- - -\n"+p+"\nv2 with\nlines\x00and bytes\n"); rc != 0 {
		t.Fatalf("overwrite: rc %d %s", rc, e)
	}
	if b, _ := os.ReadFile(p); string(b) != "v2 with\nlines\x00and bytes\n" {
		t.Errorf("content %q", b)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Errorf("mode not kept: %v", st.Mode())
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
	if _, _, rc := c.do(t, "W", "0644 no-such-user-x -\n"+p+"\nx"); rc == 0 {
		t.Error("an unknown owner is an error")
	}
}
