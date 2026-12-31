// onigirazu-agent is onigirazu's command server on a managed host: the
// protocol of the shell and Python servers (internal/ssh), with probes done
// in-process. onigirazu uploads it once per version (remote_server auto) and
// starts it as "onigirazu-agent serve" over SSH, with sudo for become.
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "serve" {
		fmt.Fprintln(os.Stderr, "usage: onigirazu-agent serve")
		os.Exit(2)
	}
	work, err := workDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(97)
	}
	err = serve(os.Stdin, os.Stdout, work)
	_ = os.RemoveAll(work)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// workDir holds the script and output files: under ~/.onigirazu/tmp, never
// in the home of another user (sudo may keep HOME)
func workDir() (string, error) {
	if home, err := os.UserHomeDir(); err == nil {
		if st, err := os.Stat(home); err == nil {
			if ownsFile(st) {
				root := filepath.Join(home, ".onigirazu", "tmp")
				if os.MkdirAll(root, 0o700) == nil {
					if d, err := os.MkdirTemp(root, "go."); err == nil {
						return d, nil
					}
				}
			}
		}
	}
	return os.MkdirTemp("", "onigirazu.")
}

func serve(in io.Reader, out io.Writer, work string) error {
	r := bufio.NewReaderSize(in, 64*1024)
	w := bufio.NewWriterSize(out, 64*1024)
	if _, err := w.WriteString("ONIGIRAZU-READY P W\n"); err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	ids := &names{users: map[uint32]string{}, groups: map[uint32]string{}}
	for n := 1; ; n++ {
		line, err := r.ReadString('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		mode, data, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		payload, err := base64.StdEncoding.DecodeString(data)
		var so, se []byte
		rc := 0
		switch {
		case err != nil:
			rc = 255
		case mode == "P":
			limit, path, _ := strings.Cut(string(payload), " ")
			so, se, rc = probeAnswer(ids, limit, path)
		case mode == "W":
			if werr := writeFile(payload); werr != nil {
				se, rc = []byte(werr.Error()+"\n"), 1
			}
		case mode == "Q":
			limit, paths, _ := strings.Cut(string(payload), "\n")
			var b bytes.Buffer
			for _, p := range strings.Split(paths, "\n") {
				rec, perr := probe(ids, atoi(limit), p)
				if perr != nil {
					rec = []byte("error " + perr.Error() + "\n")
				}
				b.Write(rec)
				b.WriteString("\x1e\n")
			}
			so = b.Bytes()
		default:
			so, se, rc = run(work, n, payload, mode == "C")
		}
		if _, err := fmt.Fprintf(w, "ONIGIRAZU %d %d %d\n", rc, len(so), len(se)); err != nil {
			return err
		}
		_, _ = w.Write(so)
		_, _ = w.Write(se)
		if err := w.Flush(); err != nil {
			return err
		}
	}
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func probeAnswer(ids *names, limit, path string) ([]byte, []byte, int) {
	rec, err := probe(ids, atoi(limit), path)
	if err != nil {
		return nil, []byte(err.Error() + "\n"), 1
	}
	return rec, nil, 0
}

// run runs a command with sh; output goes through files, so a background
// process the command leaves behind does not hold up the answer
func run(work string, n int, command []byte, combined bool) ([]byte, []byte, int) {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, []byte(err.Error()), 255
	}
	script := filepath.Join(work, scriptName)
	if err := os.WriteFile(script, command, 0o600); err != nil {
		return nil, []byte(err.Error()), 255
	}
	o, e := filepath.Join(work, "o"+strconv.Itoa(n)), filepath.Join(work, "e"+strconv.Itoa(n))
	fo, err := os.Create(o)
	if err != nil {
		return nil, []byte(err.Error()), 255
	}
	fe := fo
	if !combined {
		if fe, err = os.Create(e); err != nil {
			_ = fo.Close()
			return nil, []byte(err.Error()), 255
		}
	}
	cmd := commandFor(script)
	cmd.Stdout, cmd.Stderr = fo, fe
	devnull, _ := os.Open(os.DevNull)
	cmd.Stdin = devnull
	err = cmd.Run()
	if devnull != nil {
		_ = devnull.Close()
	}
	_ = fo.Close()
	if !combined {
		_ = fe.Close()
	}
	rc := 0
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		rc = exitCodeOf(exitErr)
	case err != nil:
		return nil, []byte(err.Error()), 127
	}
	so, _ := os.ReadFile(o) // the command may have removed its own output
	var se []byte
	if !combined {
		se, _ = os.ReadFile(e)
	}
	_ = os.Remove(o)
	_ = os.Remove(e)
	return so, se, rc
}

type names struct {
	users, groups map[uint32]string
}

func (n *names) user(id uint32) string {
	if s, ok := n.users[id]; ok {
		return s
	}
	s := "UNKNOWN"
	if u, err := user.LookupId(strconv.Itoa(int(id))); err == nil {
		s = u.Username
	}
	n.users[id] = s
	return s
}

func (n *names) group(id uint32) string {
	if s, ok := n.groups[id]; ok {
		return s
	}
	s := "UNKNOWN"
	if g, err := user.LookupGroupId(strconv.Itoa(int(id))); err == nil {
		s = g.Name
	}
	n.groups[id] = s
	return s
}

// probe describes path as the shell probe of the file modules' capture
// prints it: "absent", or "kind mode owner group size" and "+" with a
// "C:" line of the content up to limit bytes, else its sha256, "-" for
// what is not a file
func probe(ids *names, limit int, path string) ([]byte, error) {
	record, err := probeEntry(ids, limit, path)
	if err != nil || os.PathSeparator != '/' {
		return record, err
	}
	if !filepath.IsAbs(path) {
		// a later run may start in another directory
		dir, err := os.Getwd()
		if err != nil {
			return record, nil
		}
		path = dir + "/" + path
	}
	// Split before cleaning: the host follows links before "..".
	target := strings.TrimRight(path, "/")
	parent, name := filepath.Split(target)
	if name == "" || name == "." || name == ".." {
		return record, nil
	}
	if target != path {
		if st, err := os.Lstat(target); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return record, nil
		}
	}
	if real := realParent(parent); real != "" {
		record = append(record, "R:"+base64.StdEncoding.EncodeToString([]byte(real))+"\n"...)
	}
	return record, nil
}

// Resolve the existing part only. A dangling link is not a missing directory.
func realParent(dir string) string {
	suffix := ""
	for {
		dir = strings.TrimRight(dir, "/")
		if dir == "" {
			return filepath.Join("/", suffix)
		}
		st, err := os.Stat(dir)
		if err == nil {
			real, err := filepath.EvalSymlinks(dir)
			if err != nil || !st.IsDir() {
				return ""
			}
			return filepath.Join(real, suffix)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		var name string
		dir, name = filepath.Split(dir)
		if name == ".." {
			return ""
		}
		suffix = filepath.Join(name, suffix)
	}
}

func probeEntry(ids *names, limit int, path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return []byte("absent\n"), nil
	}
	if err != nil {
		return nil, err
	}
	kind := "other"
	switch m := st.Mode(); {
	case m&fs.ModeSymlink != 0:
		kind = "link"
	case m.IsDir():
		kind = "directory"
	case m.IsRegular():
		kind = "file"
	}
	// the permission bits with setuid, setgid and sticky, as stat %a prints
	m := st.Mode()
	perm := uint32(m.Perm())
	for bit, v := range map[fs.FileMode]uint32{fs.ModeSetuid: 0o4000, fs.ModeSetgid: 0o2000, fs.ModeSticky: 0o1000} {
		if m&bit != 0 {
			perm |= v
		}
	}
	uid, gid := ownerIDs(st)
	head := fmt.Sprintf("%s %o %s %s %d", kind, perm, ids.user(uid), ids.group(gid), st.Size())
	if kind == "link" {
		if target, err := os.Readlink(path); err == nil {
			return []byte(head + " -\nL:" + base64.StdEncoding.EncodeToString([]byte(target)) + "\n"), nil
		}
	}
	if kind != "file" {
		return []byte(head + " -\n"), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st.Size() <= int64(limit) {
		data, err := io.ReadAll(f)
		if err != nil {
			return nil, err
		}
		return []byte(head + " +\nC:" + base64.StdEncoding.EncodeToString(data) + "\n"), nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return []byte(head + " " + hex.EncodeToString(h.Sum(nil)) + "\n"), nil
}

// writeFile handles "MODE OWNER GROUP\npath\ncontent": MODE octal or "-"
// (keep, 0644 for a new file), OWNER/GROUP a name, an id or "-" (keep). The
// content goes to a file next to the target and is moved over it, as
// install(1) does; missing parent directories are made.
func writeFile(request []byte) error {
	head, rest, _ := bytes.Cut(request, []byte("\n"))
	path, data, ok := bytes.Cut(rest, []byte("\n"))
	f := strings.Fields(string(head))
	if !ok || len(f) != 3 || len(path) == 0 {
		return errors.New("bad write request")
	}
	target := string(path)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	st, statErr := os.Stat(target)
	mode := fs.FileMode(0o644)
	uid, gid := -1, -1
	if statErr == nil {
		mode = st.Mode().Perm() | st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)
		if u, g, known := ownerIDsOK(st); known {
			uid, gid = int(u), int(g)
		}
	}
	if f[0] != "-" {
		m, err := strconv.ParseUint(f[0], 8, 32)
		if err != nil {
			return fmt.Errorf("bad mode %q", f[0])
		}
		mode = fs.FileMode(uint32(m & 0o777)) // #nosec G115 -- masked to the permission bits
		if m&0o4000 != 0 {
			mode |= fs.ModeSetuid
		}
		if m&0o2000 != 0 {
			mode |= fs.ModeSetgid
		}
		if m&0o1000 != 0 {
			mode |= fs.ModeSticky
		}
	}
	if f[1] != "-" {
		id, err := lookupID(f[1], func(n string) (string, error) {
			u, err := user.Lookup(n)
			if err != nil {
				return getent("passwd", n, err)
			}
			return u.Uid, nil
		})
		if err != nil {
			return err
		}
		uid = id
	}
	if f[2] != "-" {
		id, err := lookupID(f[2], func(n string) (string, error) {
			g, err := user.LookupGroup(n)
			if err != nil {
				return getent("group", n, err)
			}
			return g.Gid, nil
		})
		if err != nil {
			return err
		}
		gid = id
	}
	tmp, err := os.CreateTemp(dir, ".onigirazu-")
	if err != nil {
		return err
	}
	ok = false
	defer func() {
		if !ok {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// the group first: in a setgid directory the file has its group. Then the
	// mode, while the file is ours
	first := mode &^ (fs.ModeSetuid | fs.ModeSetgid)
	if gid != -1 && chownFile(tmp.Name(), -1, gid) != nil {
		first = mode & 0o700 // tried again below
	}
	if err := os.Chmod(tmp.Name(), first); err != nil {
		return err
	}
	if uid != -1 || gid != -1 {
		err := chownFile(tmp.Name(), uid, gid)
		if errors.Is(err, fs.ErrPermission) {
			// as in Ansible: a login that cannot keep the owner and group
			// gets the file, only what was asked for must be set
			if f[1] == "-" {
				uid = -1
			}
			if f[2] == "-" {
				gid = -1
			}
			err = nil
			if uid != -1 || gid != -1 {
				err = chownFile(tmp.Name(), uid, gid)
			}
		}
		if err != nil {
			return err
		}
	}
	if mode != first { // after the owner: chown clears them
		if err := os.Chmod(tmp.Name(), mode); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp.Name(), target); err != nil {
		return err
	}
	ok = true
	return nil
}

// getent finds the id of a name from a directory service such as SSSD: the
// agent is built without cgo and reads only /etc/passwd and /etc/group
func getent(database, name string, lookupErr error) (string, error) {
	if strings.HasPrefix(name, "-") {
		return "", lookupErr // getent would take it as an option
	}
	out, err := exec.Command("getent", database, name).Output() // #nosec G204 -- no shell, the name is one argument
	if f := strings.Split(string(out), ":"); err == nil && len(f) > 2 {
		return f[2], nil
	}
	return "", lookupErr
}

// lookupID is a numeric id as it is, else the id of the name
func lookupID(s string, lookup func(string) (string, error)) (int, error) {
	if n, err := strconv.Atoi(s); err == nil {
		return n, nil
	}
	id, err := lookup(s)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(id)
}
