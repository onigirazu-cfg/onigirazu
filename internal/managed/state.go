// Package managed keeps the managed state of a playbook: the resources its
// tasks keep on every host (files, packages, services, users, groups), which
// task claims each of them and what was there before. A resource no task
// claims any more is an orphan: onigirazu removes it when it created it and
// puts it back as it was when it only took it over.
package managed

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// Version of the state file format
const Version = 1

// Origins of a resource
const (
	// OriginCreated: it was not there before onigirazu made it
	OriginCreated = "created"
	// OriginAdopted: it was there; onigirazu only changed or kept it
	OriginAdopted = "adopted"
	// OriginUnknown: nothing was captured (check mode, no_log, errors)
	OriginUnknown = "unknown"
)

// Actions for an orphan
const (
	ActionDestroy = "destroy"
	ActionRestore = "restore"
	ActionForget  = "forget"
)

// Record is one resource on one host
type Record struct {
	Host       string `json:"host"`
	Connection string `json:"connection,omitempty"`
	// User and Port are set when the play gave them
	User string `json:"user,omitempty"`
	Port int    `json:"port,omitempty"`
	Type string `json:"type"`
	ID   string `json:"id"`
	// Tasks are the keys of the tasks that claim it; none: an orphan
	Tasks []string `json:"tasks"`
	// TaskName is the name of the task that claimed it last
	TaskName string                 `json:"task_name,omitempty"`
	Origin   string                 `json:"origin"`
	Before   map[string]interface{} `json:"before,omitempty"`
	// A former delegated claim can still refer to a shared resource.
	HadDelegation bool `json:"had_delegation,omitempty"`
	// Moved: claimed over another connection type, maybe on another machine.
	Moved          bool      `json:"moved,omitempty"`
	PreventDestroy bool      `json:"prevent_destroy,omitempty"`
	FirstApplied   time.Time `json:"first_applied"`
	LastApplied    time.Time `json:"last_applied"`
}

// Address names a record: host type id
func (r *Record) Address() string {
	return r.Host + " " + r.Type + " " + r.ID
}

// Action is what happens to the record once no task claims it
func (r *Record) Action() string {
	switch {
	// A delegated capture may describe another machine than r.Host:
	// never undo it on r.Host.
	case r.PreventDestroy, r.HadDelegation, r.Moved:
		return ActionForget
	case r.Origin == OriginCreated:
		return ActionDestroy
	case r.Origin == OriginAdopted && restorable(r):
		return ActionRestore
	}
	return ActionForget
}

// restorable: the before state is enough to put the resource back
func restorable(r *Record) bool {
	switch r.Type {
	case "file":
		kind, _ := r.Before["kind"].(string)
		_, hasContent := r.Before["content"]
		return kind == "directory" || (kind == "file" && hasContent)
	case "service":
		return r.Before != nil
	}
	// an adopted package stays installed; an adopted account is kept
	return false
}

// State is the managed state of one playbook
type State struct {
	Version   int       `json:"version"`
	Playbook  string    `json:"playbook"`
	Serial    int       `json:"serial"`
	Updated   time.Time `json:"updated"`
	Resources []*Record `json:"resources"`
	// index: the records by host, type and id; Find rebuilds it when the
	// list changed under it
	index map[string]*Record
}

func recordKey(host, typ, id string) string {
	// A parent component may follow a symlink, and "link/." is the target of
	// "link". Cleaning such a path can change what it names.
	if typ == "file" && !strings.Contains("/"+id+"/", "/../") {
		target := strings.HasSuffix(id, "/.")
		id = filepath.Clean(id)
		if target {
			id += "/."
		}
	}
	return host + "\x00" + typ + "\x00" + id
}

// Path is where the state of a playbook lives: .onigirazu/<name>.state.json
// next to it, so every playbook of a directory has its own, or in
// $ONIGIRAZU_MANAGED_STATE_DIR
func Path(playbook string) string {
	base := strings.TrimSuffix(filepath.Base(playbook), filepath.Ext(playbook))
	if dir := os.Getenv("ONIGIRAZU_MANAGED_STATE_DIR"); dir != "" {
		return filepath.Join(dir, base+".state.json")
	}
	return filepath.Join(filepath.Dir(playbook), ".onigirazu", base+".state.json")
}

// Load reads a state file; a missing file is an empty state
func Load(path string) (*State, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the playbook's own state file
	if errors.Is(err, os.ErrNotExist) {
		return &State{Version: Version}, nil
	}
	if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("state %s: %w", path, err)
	}
	if s.Version > Version {
		return nil, fmt.Errorf("state %s has version %d, this onigirazu reads up to %d", path, s.Version, Version)
	}
	return &s, nil
}

// Save writes the state atomically, readable by the owner only (it holds
// the previous content of files)
func (s *State) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	s.Version = Version
	s.sort()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *State) sort() {
	sort.Slice(s.Resources, func(i, j int) bool {
		a, b := s.Resources[i], s.Resources[j]
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		return a.ID < b.ID
	})
}

// Captures from one apply share a timestamp. An absent file predates
// the copy another spelling of the path found in that same run.
func (r *Record) earlierCapture(prev *Record) bool {
	if !r.FirstApplied.Equal(prev.FirstApplied) {
		return r.FirstApplied.Before(prev.FirstApplied)
	}
	return r.Type == "file" && r.Before["kind"] == "absent" && prev.Origin == OriginAdopted
}

// Find returns the record of host/type/id
func (s *State) Find(host, typ, id string) *Record {
	// a map, not a scan: a run claims every resource of every host
	if len(s.index) != len(s.Resources) {
		s.index = make(map[string]*Record, len(s.Resources))
		for _, r := range s.Resources {
			k := recordKey(r.Host, r.Type, r.ID)
			if prev := s.index[k]; prev == nil || r.earlierCapture(prev) {
				s.index[k] = r
			}
		}
	}
	return s.index[recordKey(host, typ, id)]
}

// Remove forgets a record; false when there is none
func (s *State) Remove(host, typ, id string) bool {
	for i, r := range s.Resources {
		if recordKey(r.Host, r.Type, r.ID) == recordKey(host, typ, id) {
			s.Resources = append(s.Resources[:i], s.Resources[i+1:]...)
			s.index = nil
			return true
		}
	}
	return false
}

// Orphans are the records no task claims
func (s *State) Orphans() []*Record {
	var out []*Record
	for _, r := range s.Resources {
		if len(r.Tasks) == 0 {
			out = append(out, r)
		}
	}
	return out
}

// Clone is a deep enough copy for a dry update (plan)
func (s *State) Clone() *State {
	c := *s
	c.index = nil // it points at the original's records
	c.Resources = make([]*Record, len(s.Resources))
	for i, r := range s.Resources {
		rc := *r
		rc.Tasks = append([]string(nil), r.Tasks...)
		c.Resources[i] = &rc
	}
	return &c
}

// Scopes is what a run saw of the playbook (engine.ManagedScopes)
type Scopes struct {
	Declarations []Declaration
	Keys         map[string]bool
	Kept         []string
	// KeptFor: scope -> hosts that skipped it
	KeptFor map[string][]string
	// Hosts the plays matched; AllPlays: no play was cut short
	Hosts    map[string]bool
	AllPlays bool
}

// Run describes a finished run for Update
type Run struct {
	VerifyOnly bool
	Result     *types.PlaybookResult
	Scopes     Scopes
	// Complete: the whole playbook was run (no --tags, --skip-tags or
	// --start-at-task, not canceled); only then can claims be dropped
	Complete bool
	// AllHosts: no --limit, so a host no play matched has left the
	// playbook
	AllHosts bool
	// Adopt: a check run records the resources that exist (adopted) and
	// leaves the missing ones to the first apply
	Adopt bool
	Now   time.Time
}

// Untargeted are the hosts with records that no play of a complete,
// unlimited run matched: all they hold is orphaned
func (s *State) Untargeted(run Run) map[string]bool {
	out := map[string]bool{}
	if run.VerifyOnly || !run.Complete || !run.AllHosts || !run.Scopes.AllPlays || run.Scopes.Hosts == nil {
		return out
	}
	for _, r := range s.Resources {
		if !run.Scopes.Hosts[r.Host] {
			out[r.Host] = true
		}
	}
	return out
}

// Older state can have separate records for different spellings of a
// single file. Keep the earliest capture and all claims before pruning.
func (s *State) indexRecords() {
	s.index = make(map[string]*Record, len(s.Resources))
	records := s.Resources[:0]
	for _, r := range s.Resources {
		k := recordKey(r.Host, r.Type, r.ID)
		if prev := s.index[k]; prev != nil {
			for _, task := range r.Tasks {
				if !slices.Contains(prev.Tasks, task) {
					prev.Tasks = append(prev.Tasks, task)
				}
			}
			if r.earlierCapture(prev) {
				prev.FirstApplied, prev.Before, prev.Origin = r.FirstApplied, r.Before, r.Origin
			}
			prev.HadDelegation = prev.HadDelegation || r.HadDelegation
			prev.Moved = prev.Moved || r.Moved || prev.Connection != r.Connection
			prev.PreventDestroy = prev.PreventDestroy || r.PreventDestroy
			continue
		}
		s.index[k] = r
		records = append(records, r)
	}
	s.Resources = records
}

// Update records what the run's tasks manage and drops the claims of tasks
// that left the playbook or no longer manage a resource. It returns the
// orphans of the hosts the run touched.
func (s *State) Update(run Run) []*Record {
	if run.VerifyOnly {
		return nil
	}
	if run.Now.IsZero() {
		run.Now = time.Now().UTC()
	}
	s.indexRecords()
	s.Serial++
	s.Updated = run.Now
	held := run.holds()
	hosts := map[string]*hostRun{}
	hostRunFor := func(host string) *hostRun {
		if hosts[host] == nil {
			hosts[host] = &hostRun{executed: map[string]bool{}, declared: map[string]map[string]bool{}, claimed: map[string]bool{}, undone: map[string]bool{}}
		}
		return hosts[host]
	}
	for host := range run.Scopes.Hosts {
		hostRunFor(host)
	}
	for _, play := range run.Result.Plays {
		for _, h := range play.Hosts {
			hr := hostRunFor(h.Host)
			for _, t := range h.Tasks {
				hr.add(t)
			}
		}
	}
	for host, hr := range hosts {
		protected := map[string]bool{}
		for _, d := range hr.claims {
			if d.res.PreventDestroy {
				protected[recordKey("", d.res.Type, d.res.ID)] = true
			}
		}
		for _, d := range hr.claims {
			key := recordKey("", d.res.Type, d.res.ID)
			// one of the tasks that claim it is enough
			d.res.PreventDestroy = protected[key]
			if run.Adopt && originOf(d.res) != OriginAdopted {
				continue
			}
			s.claim(host, d, run.Now)
			s.dropDirectoryClaim(host, d, hr)
		}
		if run.Complete && !hr.unsafe {
			for _, a := range hr.absent {
				if r := s.Find(host, a.Type, a.ID); r != nil && held.reason(r) == "" {
					s.Remove(host, a.Type, a.ID)
				}
			}
		}
	}
	untargeted := s.Untargeted(run)
	var orphans []*Record
	run.Result.Kept = nil
	for _, r := range s.Resources {
		hr := hosts[r.Host]
		if hr == nil && !untargeted[r.Host] {
			continue
		}
		if why := held.reason(r); why != "" {
			if run.Complete && (hr == nil || !hr.claimed[recordKey("", r.Type, r.ID)]) {
				run.Result.Kept = append(run.Result.Kept, fmt.Sprintf("kept: %s %s on %s, %s", r.Type, r.ID, r.Host, why))
			}
			continue
		}
		if untargeted[r.Host] {
			r.Tasks = nil
		} else if run.Complete && !hr.unsafe {
			kept := r.Tasks[:0]
			for _, key := range r.Tasks {
				if keepClaim(key, r, hr, run.Scopes) {
					kept = append(kept, key)
				}
			}
			r.Tasks = kept
		}
		if len(r.Tasks) == 0 {
			orphans = append(orphans, r)
		}
	}
	// Check surviving claims only after pruning every host. Even a claim
	// retained from an earlier run can protect a shared resource.
	if len(orphans) == 0 {
		return nil
	}
	files := map[[2]string]*Record{}
	owners := map[string]bool{} // value is true if any owner ever delegated
	for _, r := range s.Resources {
		if len(r.Tasks) > 0 {
			key := recordKey("", r.Type, r.ID)
			owners[key] = owners[key] || r.HadDelegation
			if r.Type == "file" {
				files[r.fileKey()] = r
			}
		}
	}
	return slices.DeleteFunc(orphans, func(r *Record) bool {
		if r.Type == "file" {
			if owner := files[r.fileKey()]; owner != nil {
				run.Result.Kept = append(run.Result.Kept, fmt.Sprintf("kept: file %s on %s, %s is the same file (%s)", r.ID, r.Host, owner.ID, owner.Tasks[0]))
				return true
			}
		}
		delegated, owned := owners[recordKey("", r.Type, r.ID)]
		if owned && (delegated || r.HadDelegation) {
			run.Result.Kept = append(run.Result.Kept, fmt.Sprintf("kept: %s %s on %s, another host still claims this shared resource", r.Type, r.ID, r.Host))
			return true
		}
		return false
	})
}

// keepClaim: the task still exists (or may: its scope was skipped) and, if
// it ran on the host, it still declared the resource
func keepClaim(key string, r *Record, hr *hostRun, scopes Scopes) bool {
	if hr.executed[key] {
		return hr.declared[key][recordKey("", r.Type, r.ID)]
	}
	if scopes.Keys[key] {
		return true // did not run here (when, loop without items, handler)
	}
	under := func(scope string) bool { return key == scope || strings.HasPrefix(key, scope+"/") }
	for _, k := range scopes.Kept {
		if under(k) {
			return true
		}
	}
	for scope, hosts := range scopes.KeptFor {
		if !under(scope) {
			continue
		}
		for _, h := range hosts {
			if h == r.Host {
				return true
			}
		}
	}
	return false
}

type claim struct {
	user       string
	port       int
	connection string
	delegated  bool
	key, task  string
	module     string
	changed    bool
	res        types.ManagedResource
}

type hostRun struct {
	claimed  map[string]bool
	claims   []claim
	absent   []types.ManagedResource
	executed map[string]bool
	declared map[string]map[string]bool
	// undone: resources a rollback of this run put back
	undone map[string]bool
	// unsafe: a task failed or was rolled back; claims are only added
	unsafe bool
}

func (hr *hostRun) add(t types.TaskResult) {
	if (t.Failed && !t.Ignored) || t.RolledBack {
		hr.unsafe = true
		if t.RolledBack {
			for _, res := range t.Resources {
				hr.undone[recordKey("", res.Type, res.ID)] = true
			}
		}
		return
	}
	if t.TaskKey == "" || t.Skipped || t.Failed || t.ModuleFailed {
		return
	}
	hr.executed[t.TaskKey] = true
	if hr.declared[t.TaskKey] == nil {
		hr.declared[t.TaskKey] = map[string]bool{}
	}
	connection, user, port := "", "", 0
	if t.Target != nil {
		connection, user, port = t.Target.ConnectionType(), t.Target.PlayUser, t.Target.PlayPort
	}
	for _, res := range t.Resources {
		if res.Absent {
			hr.absent = append(hr.absent, res)
			continue
		}
		if hr.undone[recordKey("", res.Type, res.ID)] {
			res.Before = nil // it was seen between a change and its rollback
		}
		hr.declared[t.TaskKey][recordKey("", res.Type, res.ID)] = true
		hr.claimed[recordKey("", res.Type, res.ID)] = true
		hr.claims = append(hr.claims, claim{connection: connection, user: user, port: port, delegated: t.Delegate != "", key: t.TaskKey, task: t.TaskName, module: types.ShortModuleName(t.Module), changed: t.Changed, res: res})
	}
}

func (s *State) claim(host string, c claim, now time.Time) {
	r := s.Find(host, c.res.Type, c.res.ID)
	if r == nil {
		r = &Record{Host: host, Connection: c.connection, Type: c.res.Type, ID: c.res.ID, Origin: originOf(c.res),
			Before: c.res.Before, FirstApplied: now}
		s.Resources = append(s.Resources, r)
		if s.index != nil {
			s.index[recordKey(host, c.res.Type, c.res.ID)] = r
		}
	} else if r.Origin == OriginUnknown && c.res.Before != nil {
		r.Origin, r.Before = originOf(c.res), c.res.Before
	} else if r.Type == "file" && c.res.Before != nil {
		old, _ := r.Before["real_path"].(string)
		real, _ := c.res.Before["real_path"].(string)
		switch {
		case old == "" && real != "" && c.changed && !filepath.IsAbs(c.res.ID):
			// An older version recorded a relative path. The file here is not
			// as the task left it: this may be another directory. Cleanup
			// leaves such a file as it is; the next run captures it again.
			r.Origin, r.Before, r.FirstApplied = OriginUnknown, nil, now
		case old == "" && real != "":
			// Keep the first capture without changing the task result.
			before := make(map[string]interface{}, len(r.Before)+1)
			maps.Copy(before, r.Before)
			r.Before = before
			r.Before["real_path"] = real
		case old != "" && real != "" && old != real:
			// The link moved. Leave the old file alone.
			r.Origin, r.Before, r.FirstApplied = originOf(c.res), c.res.Before, now
		}
	}
	if !slices.Contains(r.Tasks, c.key) {
		r.Tasks = append(r.Tasks, c.key)
	}
	r.HadDelegation = r.HadDelegation || c.delegated
	r.Moved = r.Moved || r.Connection != c.connection
	r.Connection, r.User, r.Port = c.connection, c.user, c.port
	r.TaskName = c.task
	r.LastApplied = now
	r.PreventDestroy = c.res.PreventDestroy
}

// dropDirectoryClaim forgets the directory that older versions recorded for a
// copy into it, when the task now claims the file there: the directory stays
// as it is
func (s *State) dropDirectoryClaim(host string, c claim, hr *hostRun) {
	if c.module != "copy" && c.module != "template" {
		return
	}
	dir := filepath.Dir(c.res.ID)
	for _, id := range []string{dir, dir + "/"} {
		r := s.Find(host, "file", id)
		if r == nil || hr.claimed[recordKey("", "file", id)] || !slices.Contains(r.Tasks, c.key) {
			continue
		}
		if r.Tasks = slices.DeleteFunc(r.Tasks, func(key string) bool { return key == c.key }); len(r.Tasks) == 0 {
			s.Remove(host, "file", id)
		}
	}
}

// originOf tells from the capture whether the task found the resource
func originOf(res types.ManagedResource) string {
	b := res.Before
	if b == nil {
		return OriginUnknown
	}
	switch res.Type {
	case "file":
		if b["kind"] == "absent" {
			return OriginCreated
		}
	case "package":
		if list, ok := b["installed"].([]interface{}); !ok || len(list) == 0 {
			return OriginCreated
		}
	case "user", "group":
		if exists, ok := b["exists"].(bool); ok && !exists {
			return OriginCreated
		}
	}
	return OriginAdopted
}

// HostRan tells whether the run has results for host
func HostRan(result *types.PlaybookResult, host string) bool {
	for _, play := range result.Plays {
		for _, h := range play.Hosts {
			if h.Host == host {
				return true
			}
		}
	}
	return false
}

// HostFailed tells whether a task failed (not ignored) or was rolled back on
// host
func HostFailed(result *types.PlaybookResult, host string) bool {
	for _, play := range result.Plays {
		for _, h := range play.Hosts {
			if h.Host != host {
				continue
			}
			for _, t := range h.Tasks {
				if (t.Failed && !t.Ignored) || t.RolledBack {
					return true
				}
			}
		}
	}
	return false
}

// SortForDestroy orders orphans for removal: newest first, deeper paths
// before their directories, files before packages and accounts
func SortForDestroy(records []*Record) {
	rank := map[string]int{"file": 0, "service": 1, "package": 2, "user": 3, "group": 4}
	sort.SliceStable(records, func(i, j int) bool {
		a, b := records[i], records[j]
		if !a.FirstApplied.Equal(b.FirstApplied) {
			return a.FirstApplied.After(b.FirstApplied)
		}
		if rank[a.Type] != rank[b.Type] {
			return rank[a.Type] < rank[b.Type]
		}
		return len(a.ID) > len(b.ID)
	})
}

// UndoResult is the task result whose rollback removes or puts back an
// orphan
func UndoResult(r *Record) types.TaskResult {
	before := make(map[string]interface{}, len(r.Before)+1)
	for k, v := range r.Before {
		before[k] = v
	}
	if r.Type == "file" && r.Origin == OriginCreated {
		// a directory onigirazu made may hold data someone else put there
		before["_keep_nonempty_dir"] = true
	}
	return types.TaskResult{Host: r.Host, Connection: r.Connection, UndoUser: r.User, UndoPort: r.Port, TaskName: r.TaskName, Module: r.Type, Changed: true, Before: before}
}
