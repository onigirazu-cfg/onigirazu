package types

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// InventoryNameOnly preserves an inspection variable name that execution moves
// into a connection field. It carries no value.
type InventoryNameOnly struct{}

// Host represents a target host
type Host struct {
	// Kept: the group has this entry from an earlier inventory source and the
	// later one does not list the host. Entries of the host in other groups win.
	Kept                  bool   `yaml:"-" json:"-"`
	ImplicitLocalhost     bool   `yaml:"-" json:"-"`
	InventorySnapshot     bool   `yaml:"-" json:"-"` // merged inventory view, refreshable by add_host
	Name                  string `yaml:"name"`
	Address               string `yaml:"address"`
	Port                  int    `yaml:"port,omitempty"`
	User                  string `yaml:"user,omitempty"`
	Password              string `yaml:"password,omitempty"`
	KeyFile               string `yaml:"key_file,omitempty"`
	InsecureIgnoreHostKey bool   `yaml:"insecure_ignore_host_key,omitempty"`
	// SSHArgs: ansible_ssh_common_args and ansible_ssh_extra_args
	// (ConnectTimeout, ProxyJump, ProxyCommand are used)
	SSHArgs string                 `yaml:"-" json:"-"`
	Vars    map[string]interface{} `yaml:"vars,omitempty"`
	// ConnectionSecrets preserves host-level password variables outside inventory listings.
	ConnectionSecrets map[string]interface{} `yaml:"-" json:"-"`
	// Ansible fields are copies of variables, unlike native inventory fields.
	AnsibleHost bool `yaml:"-" json:"-"`
	// HostLine keeps the original names of literal INI connection settings.
	HostLine map[string]interface{} `yaml:"-" json:"-"`
	// PortInName: the port is only in the name of the host (web:2222), so it
	// counts only when no earlier inventory source lists the host.
	PortInName bool `yaml:"-" json:"-"`
	// INI and simple lists ignore a plain group port even when the host omits it.
	ListDefault bool `yaml:"-" json:"-"`
	// Only the defaults supplied by the play survive in rollback snapshots.
	PlayUser string `yaml:"-" json:"-"`
	PlayPort int    `yaml:"-" json:"-"`
	// Emptied has the settings an INI line sets to nothing: the value of an
	// earlier inventory source does not come back.
	Emptied []string `yaml:"-" json:"-"`
	// BecomePassword is given to sudo (ansible_become_password); never
	// written anywhere
	BecomePassword string `yaml:"-" json:"-"`

	// Privilege escalation of the task being run on this host; set per task by
	// the module registry, never read from inventory
	Become     bool   `yaml:"-" json:"-"`
	BecomeUser string `yaml:"-" json:"-"`
	// Environment of the current task, set by the registry for the executor
	Environment  map[string]string `yaml:"-" json:"-"`
	BecomeMethod string            `yaml:"-" json:"-"`
}

// ConnectionType returns the short name of the explicit connection type, ""
// if none is set. Another value connects over SSH; it is not returned as it
// is, a wrong template could hold a secret.
func (h Host) ConnectionType() string {
	name, _ := h.Vars["onigirazu_connection"].(string)
	if name == "" {
		name, _ = h.Vars["ansible_connection"].(string)
	}
	switch name {
	case "":
		return ""
	case "local", "ansible.builtin.local", "ansible.legacy.local":
		return "local"
	case "docker", "community.docker.docker":
		return "docker"
	case "podman", "containers.podman.podman":
		return "podman"
	case "winrm", "ansible.builtin.winrm", "ansible.legacy.winrm":
		return "winrm"
	}
	return "ssh"
}

// UnmarshalYAML implements custom YAML unmarshaling for Host
// This allows capturing both standard fields and Onigirazu-style variables (onigirazu_host, onigirazu_user, etc.)
func (h *Host) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// First unmarshal as a map to get all fields
	var hostMap map[string]interface{}
	if err := unmarshal(&hostMap); err != nil {
		return err
	}

	// Define reserved field names that map to struct fields
	reservedFields := map[string]bool{
		"name":                     true,
		"address":                  true,
		"port":                     true,
		"user":                     true,
		"password":                 true,
		"key_file":                 true,
		"insecure_ignore_host_key": true,
		"vars":                     true,
	}

	// Initialize Vars map
	h.Vars = make(map[string]interface{})

	// Extract known fields
	if name, ok := hostMap["name"].(string); ok {
		h.Name = name
	}
	if address, ok := hostMap["address"].(string); ok {
		h.Address = address
	}
	if port, ok := hostMap["port"].(int); ok {
		h.Port = port
	}
	if user, ok := hostMap["user"].(string); ok {
		h.User = user
	}
	if password, ok := hostMap["password"].(string); ok {
		h.Password = password
	}
	if keyFile, ok := hostMap["key_file"].(string); ok {
		h.KeyFile = keyFile
	}
	if insecure, ok := hostMap["insecure_ignore_host_key"].(bool); ok {
		h.InsecureIgnoreHostKey = insecure
	}

	// Handle vars field if it exists (nested vars)
	if vars, ok := hostMap["vars"].(map[string]interface{}); ok {
		for k, v := range vars {
			h.Vars[k] = v
		}
	}

	// Collect all other fields (including onigirazu_* variables) into Vars
	for key, value := range hostMap {
		if !reservedFields[key] {
			h.Vars[key] = value
		}
	}

	return nil
}

// UnmarshalJSON implements custom JSON unmarshaling for Host
func (h *Host) UnmarshalJSON(data []byte) error {
	// First unmarshal as a map to get all fields
	var hostMap map[string]interface{}
	if err := json.Unmarshal(data, &hostMap); err != nil {
		return err
	}

	// Define reserved field names that map to struct fields
	reservedFields := map[string]bool{
		"name":                     true,
		"address":                  true,
		"port":                     true,
		"user":                     true,
		"password":                 true,
		"key_file":                 true,
		"insecure_ignore_host_key": true,
		"vars":                     true,
	}

	// Initialize Vars map
	h.Vars = make(map[string]interface{})

	// Extract known fields
	if name, ok := hostMap["name"].(string); ok {
		h.Name = name
	}
	if address, ok := hostMap["address"].(string); ok {
		h.Address = address
	}
	// JSON numbers are float64 by default
	if port, ok := hostMap["port"].(float64); ok {
		h.Port = int(port)
	}
	if user, ok := hostMap["user"].(string); ok {
		h.User = user
	}
	if password, ok := hostMap["password"].(string); ok {
		h.Password = password
	}
	if keyFile, ok := hostMap["key_file"].(string); ok {
		h.KeyFile = keyFile
	}
	if insecure, ok := hostMap["insecure_ignore_host_key"].(bool); ok {
		h.InsecureIgnoreHostKey = insecure
	}

	// Handle vars field if it exists (nested vars)
	if vars, ok := hostMap["vars"].(map[string]interface{}); ok {
		for k, v := range vars {
			h.Vars[k] = v
		}
	}

	// Collect all other fields into Vars
	for key, value := range hostMap {
		if !reservedFields[key] {
			h.Vars[key] = value
		}
	}

	return nil
}

// Inventory represents a host inventory
type Inventory struct {
	AnsibleGroupsOnly bool              `yaml:"-" json:"-"` // another source must supply hosts
	LocalhostVars     map[string]any    `yaml:"-" json:"-"` // host_vars for implicit localhost
	Hosts             []Host            `yaml:"hosts"`
	Groups            map[string]*Group `yaml:"groups,omitempty"`
}

// Task represents a single task
type Task struct {
	Warnings []string `yaml:"-" json:"-"`
	Name     string   `yaml:"name"`
	// NameGenerated: the task had no name and the parser gave it one; results
	// show the module name instead, as Ansible does (keys keep the name)
	NameGenerated bool                   `yaml:"-" json:"-"`
	Module        string                 `yaml:"module"`
	Args          map[string]interface{} `yaml:"args,omitempty"`
	When          string                 `yaml:"when,omitempty"`
	Loop          *Loop                  `yaml:"loop,omitempty"`
	Register      string                 `yaml:"register,omitempty"`
	// RegisterVars are register projections (ansible-core 2.20): variable
	// name -> expression over _task.result and the task's variables
	RegisterVars map[string]string `yaml:"-" json:"-"`
	IgnoreErrors bool              `yaml:"ignore_errors,omitempty"`
	// IgnoreErrorsExpr is a templated ignore_errors ("{{ item.optional }}"):
	// true for any loop item ignores the whole task (ansible-core 2.21)
	IgnoreErrorsExpr string `yaml:"-" json:"-"`
	// IgnoreUnreachable keeps an unreachable host's failure from failing the task
	IgnoreUnreachable    bool `yaml:"ignore_unreachable,omitempty"`
	IgnoreUnreachableSet bool `yaml:"-" json:"-"`
	// BreakWhen ends a loop after the item whose result makes it true
	BreakWhen   string        `yaml:"break_when,omitempty"`
	Tags        []string      `yaml:"tags,omitempty"`
	Notify      []string      `yaml:"notify,omitempty"`
	Listen      string        `yaml:"listen,omitempty"`
	TimeoutSet  bool          `yaml:"-" json:"-"`
	Timeout     time.Duration `yaml:"timeout,omitempty"`
	Retries     int           `yaml:"retries,omitempty"`
	Delay       time.Duration `yaml:"delay,omitempty"`
	Until       string        `yaml:"until,omitempty"`
	ChangedWhen string        `yaml:"changed_when,omitempty"`
	FailedWhen  string        `yaml:"failed_when,omitempty"`
	Include     string        `yaml:"include,omitempty"`
	Serial      bool          `yaml:"serial,omitempty"`
	RetryDelay  time.Duration `yaml:"retry_delay,omitempty"`
	Become      bool          `yaml:"become,omitempty"`
	// BecomeSet tells become: false (run without escalation even in a play
	// with become: true) from no become at all
	BecomeSet  bool   `yaml:"-" json:"-"`
	BecomeExpr string `yaml:"-" json:"-"`
	// IncludedRole is the role of an include_role/import_role task, loaded
	// by the parser
	IncludedRole *Role `yaml:"-" json:"-"`
	IncludeError error `yaml:"-" json:"-"`
	// Diff asks modules for the before/after of what they change (--diff)
	Diff bool `yaml:"-" json:"-"`
	// ShowDiff is the keyword diff: it wins over --diff
	ShowDiff *bool `yaml:"diff,omitempty"`
	// RetriesExpr and DelayExpr are retries/delay given as templates,
	// rendered per host
	RetriesExpr string `yaml:"-" json:"-"`
	DelayExpr   string `yaml:"-" json:"-"`
	// Listens are all the topics of a handler's listen (a string or a list)
	Listens       []string `yaml:"-" json:"-"`
	BecomeUser    string   `yaml:"become_user,omitempty"`
	BecomeMethod  string   `yaml:"become_method,omitempty"`
	RunOnce       bool     `yaml:"run_once,omitempty"`
	DelegateFacts bool     `yaml:"delegate_facts,omitempty"`
	DelegateTo    string   `yaml:"delegate_to,omitempty"`
	// block / rescue / always (a task with a block has no module)
	Block  []Task `yaml:"block,omitempty"`
	Rescue []Task `yaml:"rescue,omitempty"`
	Always []Task `yaml:"always,omitempty"`
	// set by the engine on tasks inside a block with a rescue section: their
	// failure is handled by the rescue and does not fail the play by itself
	Rescuable bool `yaml:"-"`
	// CheckMode overrides --check for this task (check_mode: true/false)
	CheckMode *bool `yaml:"check_mode,omitempty"`
	// Environment variables for the commands the task runs
	Environment any `yaml:"environment,omitempty"`
	// Vars are variables of this task only
	Vars map[string]interface{} `yaml:"vars,omitempty"`
	// NoLog hides the task's arguments, output and errors from logs and state
	NoLog    bool `yaml:"no_log,omitempty"`
	NoLogSet bool `yaml:"-" json:"-"`
	// Throttle limits how many hosts run the task at once (a number or a
	// template of one)
	Throttle string `yaml:"throttle,omitempty"`
	// Async: the task may take at most this many seconds; Poll: how often
	// Ansible checks it (0 = do not wait). Async 0: a normal task.
	Async int `yaml:"async,omitempty"`
	Poll  int `yaml:"poll,omitempty"`
	// PollSet: poll was written (Ansible's default is 10)
	PollSet bool `yaml:"-" json:"-"`
	// PreventDestroy: when the task leaves the playbook, its resources are
	// forgotten, never removed or restored
	PreventDestroy bool `yaml:"prevent_destroy,omitempty"`
	// Capture: record what the task's target is like in check mode too
	// (apply --check --adopt)
	Capture bool `yaml:"-" json:"-"`
	// Key identifies the task across runs (play, role, block path and
	// name); the engine assigns it
	Key string `yaml:"-" json:"-"`
	// ManagedID is local to one run. IncludeGroups identify flattened includes.
	ManagedID     int      `yaml:"-" json:"-"`
	IncludeGroups []uint64 `yaml:"-" json:"-"`
	// IncludeParams keeps include arguments above task vars and set_fact.
	IncludeParams map[string]any `yaml:"-" json:"-"`
	// IncludeStatic: Include came from import_tasks
	IncludeStatic bool `yaml:"-" json:"-"`
	// OnceGroup marks the tasks of an include_tasks with run_once (set by
	// the parser): as in Ansible they run on one host per batch only
	OnceGroup string `yaml:"-" json:"-"`
}

// TaskKeyError identifies invalid task keys in files loaded during expansion.
type TaskKeyError string

func (e TaskKeyError) Error() string { return string(e) }

// taskAction checks Ansible syntax before any key can be mistaken for a module.
func (t *Task) taskAction(fields map[string]any, reserved map[string]bool, line int) (string, error) {
	var actions, unsupported []string
	keys := slices.Sorted(maps.Keys(fields))
	for _, key := range keys {
		v := fields[key]
		switch key {
		case "collections":
			continue
		case "any_errors_fatal", "become_exe", "become_flags", "connection", "debugger", "module_defaults", "port", "remote_user":
			if v == nil || v == "" || key == "debugger" && v == "never" {
				continue
			}
			if defaults, ok := v.(map[string]any); key == "module_defaults" && ok && len(defaults) == 0 {
				continue
			}
			unsupported = append(unsupported, key)
		case "block", "include", "include_tasks", "import_tasks":
			actions = append(actions, key)
		default:
			if !reserved[key] {
				actions = append(actions, key)
			}
		}
	}
	name := t.Name
	if name == "" && len(actions) > 0 {
		name = actions[0]
	}
	label := fmt.Sprintf("line %d: task %q", line, name)
	for _, key := range unsupported {
		t.Warnings = append(t.Warnings, fmt.Sprintf("task %q: %s is not supported and has no effect", name, key))
	}
	if len(actions) > 1 {
		return "", TaskKeyError(fmt.Sprintf("%s: conflicting action statements: %s", label, strings.Join(actions, ", ")))
	}
	if _, block := fields["block"]; block {
		for _, key := range keys {
			switch key {
			case "register", "loop", "loop_control", "until", "retries", "delay", "changed_when", "failed_when", "async", "poll":
			default:
				if !strings.HasPrefix(key, "with_") {
					continue
				}
			}
			return "", TaskKeyError(fmt.Sprintf("%s: '%s' is not a valid attribute for a block", label, key))
		}
	}
	if len(actions) == 1 && !reserved[actions[0]] {
		return actions[0], nil
	}
	return "", nil
}

// UnmarshalYAML accepts both explicit module: and Ansible task syntax.
func (t *Task) UnmarshalYAML(value *yaml.Node) error {
	var taskMap map[string]interface{}
	if err := value.Decode(&taskMap); err != nil {
		return err
	}
	shortModuleKeys(taskMap)

	// Define reserved field names that are not module arguments
	reservedFields := map[string]bool{
		"name":               true,
		"module":             true,
		"args":               true,
		"when":               true,
		"loop":               true,
		"register":           true,
		"ignore_errors":      true,
		"tags":               true,
		"notify":             true,
		"listen":             true,
		"timeout":            true,
		"retries":            true,
		"delay":              true,
		"until":              true,
		"break_when":         true,
		"ignore_unreachable": true,
		"changed_when":       true,
		"failed_when":        true,
		"include":            true,
		"include_tasks":      true,
		"import_tasks":       true,
		"serial":             true,
		"retry_delay":        true,
		"become":             true,
		"become_user":        true,
		"become_method":      true,
		"run_once":           true,
		"delegate_to":        true,
		"delegate_facts":     true,
		"block":              true,
		"rescue":             true,
		"always":             true,
		"check_mode":         true,
		"diff":               true,
		"environment":        true,
		"vars":               true,
		"no_log":             true,
		"prevent_destroy":    true,
		"throttle":           true,
		"async":              true,
		"poll":               true,
		"loop_control":       true,
		"with_items":         true,
		"with_list":          true,
		"with_dict":          true,
		"with_sequence":      true,
	}
	for key := range taskMap {
		if strings.HasPrefix(key, "with_") {
			reservedFields[key] = true
		}
	}

	t.Name, _ = taskMap["name"].(string)
	var action string
	if _, explicit := taskMap["module"]; !explicit {
		var err error
		action, err = t.taskAction(taskMap, reservedFields, value.Line)
		if err != nil {
			return err
		}
	}

	t.Environment = taskMap["environment"]
	t.DelegateFacts, _ = yamlBool(taskMap["delegate_facts"])
	if vars, ok := taskMap["vars"].(map[string]interface{}); ok {
		t.Vars = vars
	}
	for _, key := range []string{"no_log", "check_mode", "diff", "ignore_unreachable"} {
		raw := taskMap[key]
		if raw == nil {
			continue
		}
		v, ok := keywordBool(key, raw)
		if !ok {
			return fmt.Errorf("%s is not a boolean", key)
		}
		switch key {
		case "check_mode":
			t.CheckMode = &v
		case "diff":
			t.ShowDiff = &v
		case "no_log":
			t.NoLog, t.NoLogSet = v, true
		case "ignore_unreachable":
			t.IgnoreUnreachable, t.IgnoreUnreachableSet = v, true
		}
	}
	if keep, ok := yamlBool(taskMap["prevent_destroy"]); ok {
		t.PreventDestroy = keep
	}
	if v, ok := taskMap["throttle"]; ok && v != nil {
		t.Throttle = fmt.Sprint(v)
	}
	// async / poll: whole seconds
	for key, dst := range map[string]*int{"async": &t.Async, "poll": &t.Poll} {
		v, ok := taskMap[key]
		if !ok || v == nil {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(v)))
		if err != nil || n < 0 {
			return fmt.Errorf("%s must be a whole number of seconds, got %v", key, v)
		}
		*dst = n
		if key == "poll" {
			t.PollSet = true
		}
	}
	// with_items / with_list: the old spelling of loop; with_items also
	// expands items that are lists, one level ([[1, 2], 3] is 1, 2, 3)
	for _, key := range []string{"with_items", "with_list"} {
		switch items := taskMap[key].(type) {
		case []interface{}:
			t.Loop = &Loop{Items: items, FlattenOnce: key == "with_items"}
		case string:
			t.Loop = &Loop{Expr: items, FlattenOnce: key == "with_items"}
		}
	}
	// with_sequence: start=1 end=5 stride=1 format=web%02d, or count=3
	if seq, ok := taskMap["with_sequence"].(string); ok {
		items, err := sequenceItems(seq)
		if err != nil {
			return fmt.Errorf("with_sequence: %w", err)
		}
		t.Loop = &Loop{Items: items}
	}
	// with_dict: loop over {key, value} items of a dictionary
	switch d := taskMap["with_dict"].(type) {
	case map[string]interface{}:
		keys := make([]string, 0, len(d))
		for k := range d {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		items := make([]interface{}, 0, len(keys))
		for _, k := range keys {
			items = append(items, map[string]interface{}{"key": k, "value": d[k]})
		}
		t.Loop = &Loop{Items: items}
	case string:
		inner := strings.TrimSpace(d)
		if strings.HasPrefix(inner, "{{") && strings.HasSuffix(inner, "}}") {
			inner = strings.TrimSpace(inner[2 : len(inner)-2])
		}
		t.Loop = &Loop{Expr: "(" + inner + ") | dict2items"}
	}

	// with_<lookup>: the items of that lookup, as in Ansible; an unknown
	// with_ is an error, not a task that silently runs once
	for key, value := range taskMap {
		name, ok := strings.CutPrefix(key, "with_")
		if !ok || name == "items" || name == "list" || name == "dict" || name == "sequence" {
			continue
		}
		if !WithLookups[name] {
			return fmt.Errorf("%s is not supported; use loop, or with_items, with_list, with_dict, with_sequence, with_%s", key, strings.Join(sortedKeys(WithLookups), ", with_"))
		}
		t.Loop = &Loop{Lookup: name, Terms: value}
	}

	// Decode nested tasks from the original nodes to keep their line numbers.
	if taskMap["block"] != nil || taskMap["rescue"] != nil || taskMap["always"] != nil {
		var nested struct{ Block, Rescue, Always []Task }
		if err := value.Decode(&nested); err != nil {
			return err
		}
		t.Block, t.Rescue, t.Always = nested.Block, nested.Rescue, nested.Always
	}

	// Extract module field first (will be overridden later if it's a map)
	if module, ok := taskMap["module"].(string); ok {
		t.Module = module
	}
	t.When = conditionValue(taskMap["when"])
	switch register := taskMap["register"].(type) {
	case string:
		t.Register = register
	case map[string]interface{}:
		t.RegisterVars = make(map[string]string, len(register))
		for name, expr := range register {
			t.RegisterVars[name] = fmt.Sprint(expr)
		}
	}
	if ignoreErrors, ok := yamlBool(taskMap["ignore_errors"]); ok {
		t.IgnoreErrors = ignoreErrors
	} else if s, ok := taskMap["ignore_errors"].(string); ok && strings.Contains(s, "{{") {
		t.IgnoreErrorsExpr = s
	}
	// an invalid ignore_errors value is false, as in ansible-core 2.21
	t.BreakWhen = conditionValue(taskMap["break_when"])
	// include, include_tasks and import_tasks are expanded by the parser
	for _, key := range []string{"include", "include_tasks", "import_tasks"} {
		include, _ := taskMap[key].(string)
		if options, ok := taskMap[key].(map[string]any); ok {
			include, _ = options["file"].(string)
		}
		if include != "" {
			t.Include, t.IncludeStatic = include, key == "import_tasks"
		}
	}
	if serial, ok := yamlBool(taskMap["serial"]); ok {
		t.Serial = serial
	}
	switch r := taskMap["retries"].(type) {
	case nil:
	case int:
		t.Retries = r
	case float64: // 2.0, and 2.5 is 2 as in Ansible
		if !(math.Abs(r) < math.MaxInt32) { // also .nan
			return fmt.Errorf("retries: %v is not a number of attempts", r)
		}
		t.Retries = int(r)
	case string: // a number, or a template rendered per host
		if n, err := strconv.ParseFloat(strings.TrimSpace(r), 64); err == nil && math.Abs(n) < math.MaxInt32 {
			t.Retries = int(n)
		} else if strings.Contains(r, "{{") {
			t.RetriesExpr = r
		} else {
			return fmt.Errorf("retries: %q is not a number", r)
		}
	default:
		return fmt.Errorf("retries: %v is not a number", r)
	}
	if value, present := taskMap["become"]; present {
		if become, ok := yamlBool(value); ok {
			t.Become, t.BecomeSet = become, true
		} else if expr, ok := value.(string); ok && strings.Contains(expr, "{{") {
			t.BecomeExpr, t.BecomeSet = expr, true
		} else {
			return fmt.Errorf("become: %v is not a boolean", value)
		}
	}
	if becomeUser, ok := taskMap["become_user"].(string); ok {
		t.BecomeUser = becomeUser
	}
	if becomeMethod, ok := taskMap["become_method"].(string); ok {
		t.BecomeMethod = becomeMethod
	}
	if runOnce, ok := yamlBool(taskMap["run_once"]); ok {
		t.RunOnce = runOnce
	}
	if delegateTo, ok := taskMap["delegate_to"].(string); ok {
		t.DelegateTo = delegateTo
	}

	// Handle tags: a list, or one string ("setup" or "setup, config")
	if str, ok := taskMap["tags"].(string); ok {
		for _, tag := range strings.Split(str, ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				t.Tags = append(t.Tags, tag)
			}
		}
	}
	if tags, ok := taskMap["tags"]; ok {
		if tagSlice, ok := tags.([]interface{}); ok {
			t.Tags = make([]string, len(tagSlice))
			for i, tag := range tagSlice {
				if tagStr, ok := tag.(string); ok {
					t.Tags[i] = tagStr
				}
			}
		}
	}

	// Handle notify
	// notify: a handler name or a list of them
	switch notify := taskMap["notify"].(type) {
	case string:
		t.Notify = []string{notify}
	case []interface{}:
		t.Notify = []string{} // an empty list stops the notify of a block
		for _, n := range notify {
			if nStr, ok := n.(string); ok {
				t.Notify = append(t.Notify, nStr)
			}
		}
	}

	// Handle listen: one topic or a list of them
	switch l := taskMap["listen"].(type) {
	case string:
		t.Listen, t.Listens = l, []string{l}
	case []interface{}:
		for _, v := range l {
			if topic, ok := v.(string); ok {
				t.Listens = append(t.Listens, topic)
			}
		}
		if len(t.Listens) > 0 {
			t.Listen = t.Listens[0]
		}
	}

	// Handle duration fields
	if raw := taskMap["timeout"]; raw != nil {
		d, ok := durationValue(raw)
		if !ok || d < 0 {
			return fmt.Errorf("timeout must be a non-negative duration or number of seconds")
		}
		t.Timeout, t.TimeoutSet = d, true
	}
	if d, ok := durationValue(taskMap["delay"]); ok {
		t.Delay = d
	} else if str, ok := taskMap["delay"].(string); ok && strings.Contains(str, "{{") {
		t.DelayExpr = str
	}
	if d, ok := durationValue(taskMap["retry_delay"]); ok {
		t.RetryDelay = d
	}

	// Handle string fields
	t.Until = conditionValue(taskMap["until"])
	t.ChangedWhen = conditionValue(taskMap["changed_when"])
	t.FailedWhen = conditionValue(taskMap["failed_when"])

	// Handle loop
	if loop, ok := taskMap["loop"]; ok {
		var loopMap map[string]interface{}

		// Try to extract loop as map[string]interface{} (standard YAML parsing)
		if lm, ok := loop.(map[string]interface{}); ok {
			loopMap = lm
		} else if lmInterface, ok := loop.(map[interface{}]interface{}); ok {
			// Convert map[interface{}]interface{} to map[string]interface{}
			// This is the default YAML parser behavior
			loopMap = make(map[string]interface{})
			for k, v := range lmInterface {
				if keyStr, ok := k.(string); ok {
					loopMap[keyStr] = v
				}
			}
		}

		switch l := loop.(type) {
		case []interface{}: // loop: [a, b]
			t.Loop = &Loop{Items: l}
		case string: // loop: "{{ list_var }}"
			t.Loop = &Loop{Expr: l}
		}

		if loopMap != nil {
			t.Loop = &Loop{}

			// Extract items field: a list, or an expression that yields one
			switch items := loopMap["items"].(type) {
			case []interface{}:
				t.Loop.Items = items
			case string:
				t.Loop.Expr = items
			}

			// Extract variable field (YAML tag says "var" but we accept both)
			if variable, ok := loopMap["var"].(string); ok {
				t.Loop.Variable = variable
			} else if variable, ok := loopMap["variable"].(string); ok {
				t.Loop.Variable = variable
			}

			// Extract range field
			if loopRange, ok := loopMap["range"].(string); ok {
				t.Loop.Range = loopRange
			}

			// Extract index field
			if index, ok := loopMap["index"].(string); ok {
				t.Loop.Index = index
			}
		}
	}

	// loop_control: loop_var / index_var name the item and index variables
	if lc, ok := taskMap["loop_control"].(map[string]interface{}); ok && t.Loop != nil {
		if v, ok := lc["loop_var"].(string); ok {
			t.Loop.Variable = v
		}
		if v, ok := lc["index_var"].(string); ok {
			t.Loop.Index = v
		}
	}

	// Initialize Args map
	t.Args = make(map[string]interface{})

	// Check if there's an explicit "args" field (old syntax)
	if args, ok := taskMap["args"]; ok {
		if argsMap, ok := args.(map[string]interface{}); ok {
			t.Args = argsMap
		} else if argsMapInterface, ok := args.(map[interface{}]interface{}); ok {
			// Convert map[interface{}]interface{} to map[string]interface{}
			t.Args = make(map[string]interface{})
			for k, v := range argsMapInterface {
				if keyStr, ok := k.(string); ok {
					t.Args[keyStr] = v
				}
			}
		}
	} else {
		// Check for nested syntax: parameters under module field
		if module, ok := taskMap["module"]; ok {
			if moduleMap, ok := module.(map[string]interface{}); ok {
				// Nested syntax: module is a map containing module name and parameters
				for key, value := range moduleMap {
					if key == "type" {
						// Module name specified as "type" field
						if moduleStr, ok := value.(string); ok {
							t.Module = moduleStr
						}
					} else {
						// All other fields are module arguments
						t.Args[key] = value
					}
				}
			} else if moduleMapInterface, ok := module.(map[interface{}]interface{}); ok {
				// Nested syntax with interface{} keys (YAML default)
				for k, v := range moduleMapInterface {
					if keyStr, ok := k.(string); ok {
						if keyStr == "type" {
							// Module name specified as "type" field
							if moduleStr, ok := v.(string); ok {
								t.Module = moduleStr
							}
						} else {
							// All other fields are module arguments
							t.Args[keyStr] = v
						}
					}
				}
			} else if moduleStr, ok := module.(string); ok {
				// Standard syntax: module is just a string
				t.Module = moduleStr
				// Collect all non-reserved fields as module arguments
				for key, value := range taskMap {
					if !reservedFields[key] {
						t.Args[key] = value
					}
				}
			}
		}
	}

	if err := t.applyShortForm(taskMap, action); err != nil {
		return err
	}
	CanonicalArgs(t.Module, t.Args)
	return nil
}

// CommandEnvironment copies the resolved environment for a host executor.
func (t *Task) CommandEnvironment() map[string]string {
	env, _ := t.Environment.(map[string]any)
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = fmt.Sprint(v)
	}
	return out
}

// MarshalYAML formats a task with the module name as a field.
func (t *Task) MarshalYAML() (interface{}, error) {
	// Create a map to hold the task structure
	result := make(map[string]interface{})

	// Add name if present
	if t.Name != "" {
		result["name"] = t.Name
	}

	// Add module with its arguments using new syntax
	// Instead of "module: { type: package, ... }", use "package: { ... }"
	if t.Module != "" && len(t.Args) > 0 {
		result[t.Module] = t.Args
	}

	// Add task-level fields
	if t.Environment != nil {
		result["environment"] = t.Environment
	}
	if t.DelegateTo != "" {
		result["delegate_to"] = t.DelegateTo
	}
	if t.DelegateFacts {
		result["delegate_facts"] = true
	}
	if t.When != "" {
		result["when"] = t.When
	}
	if t.Loop != nil {
		result["loop"] = t.Loop
	}
	if t.Register != "" {
		result["register"] = t.Register
	}
	if t.IgnoreErrors {
		result["ignore_errors"] = t.IgnoreErrors
	}
	if len(t.Tags) > 0 {
		result["tags"] = t.Tags
	}
	if len(t.Notify) > 0 {
		result["notify"] = t.Notify
	}
	if t.Listen != "" {
		result["listen"] = t.Listen
	}
	if t.NoLogSet || t.NoLog {
		result["no_log"] = t.NoLog
	}
	if t.IgnoreUnreachableSet || t.IgnoreUnreachable {
		result["ignore_unreachable"] = t.IgnoreUnreachable
	}
	if t.CheckMode != nil {
		result["check_mode"] = *t.CheckMode
	}
	if t.ShowDiff != nil {
		result["diff"] = *t.ShowDiff
	}
	if t.TimeoutSet || t.Timeout > 0 {
		result["timeout"] = t.Timeout.String()
	}
	if t.Retries > 0 {
		result["retries"] = t.Retries
	}
	if t.Delay > 0 {
		result["delay"] = t.Delay.String()
	}
	if t.Until != "" {
		result["until"] = t.Until
	}
	if t.ChangedWhen != "" {
		result["changed_when"] = t.ChangedWhen
	}
	if t.FailedWhen != "" {
		result["failed_when"] = t.FailedWhen
	}
	if t.Include != "" {
		result["include"] = t.Include
	}
	if t.Serial {
		result["serial"] = t.Serial
	}
	if t.RetryDelay > 0 {
		result["retry_delay"] = t.RetryDelay.String()
	}

	for key, list := range map[string][]Task{"block": t.Block, "rescue": t.Rescue, "always": t.Always} {
		if len(list) > 0 {
			result[key] = list
		}
	}

	return result, nil
}

// Play represents a set of tasks to execute
type Play struct {
	Warnings          []string      `yaml:"-" json:"-"`
	CheckMode         *bool         `yaml:"check_mode,omitempty"`
	ShowDiff          *bool         `yaml:"diff,omitempty"`
	NoLog             bool          `yaml:"no_log,omitempty"`
	IgnoreUnreachable bool          `yaml:"ignore_unreachable,omitempty"`
	Timeout           time.Duration `yaml:"timeout,omitempty"`

	RemoteUser   string                 `yaml:"remote_user,omitempty" json:"remote_user,omitempty"`
	Port         any                    `yaml:"port,omitempty" json:"port,omitempty"`
	Connection   string                 `yaml:"connection,omitempty" json:"connection,omitempty"`
	Name         string                 `yaml:"name"`
	Hosts        string                 `yaml:"hosts"`
	Vars         map[string]interface{} `yaml:"vars,omitempty"`
	VarsFiles    []string               `yaml:"vars_files,omitempty"`
	Tasks        []Task                 `yaml:"tasks"`
	PreTasks     []Task                 `yaml:"pre_tasks,omitempty"`
	PostTasks    []Task                 `yaml:"post_tasks,omitempty"`
	Handlers     []Task                 `yaml:"handlers,omitempty"`
	Become       bool                   `yaml:"become,omitempty"`
	BecomeExpr   string                 `yaml:"-" json:"-"`
	BecomeUser   string                 `yaml:"become_user,omitempty"`
	BecomeMethod string                 `yaml:"become_method,omitempty"`
	Tags         []string               `yaml:"tags,omitempty"`
	When         string                 `yaml:"when,omitempty"`
	Serial       interface{}            `yaml:"serial,omitempty"`
	// Strategy: "linear" (default; every task on all hosts, then the next)
	// or "free" (every host runs the play's tasks at its own pace)
	Strategy string `yaml:"strategy,omitempty"`
	// ArgumentSpecs validates the play's variables before its tasks run
	// (ansible-core 2.20 play argument specs): options as in a role's
	// meta/argument_specs.yml
	ArgumentSpecs map[string]interface{} `yaml:"argument_specs,omitempty"`
	// Throttle of the play: how many hosts run a task at once, for tasks
	// without their own throttle
	Throttle          string `yaml:"throttle,omitempty"`
	MaxFailPercentage *int   `yaml:"max_fail_percentage,omitempty"`
	AnyErrorsFatal    bool   `yaml:"any_errors_fatal,omitempty"`
	ForceHandlers     bool   `yaml:"force_handlers,omitempty"`
	// HealthCheck runs after every batch on its hosts; OnUnhealthy is
	// rollback (default with health checks), stop or continue
	HealthCheck []Task `yaml:"health_check,omitempty"`
	// Verify are goss-style checks of the hosts' state, run after the play's
	// tasks and handlers (the verify module); `onigirazu verify` runs only them
	Verify       []map[string]interface{} `yaml:"verify,omitempty"`
	OnUnhealthy  string                   `yaml:"on_unhealthy,omitempty"`
	IgnoreErrors bool                     `yaml:"ignore_errors,omitempty"`
	GatherFacts  bool                     `yaml:"gather_facts,omitempty"`
	// Environment of every task of the play; a task's own environment wins
	Environment any             `yaml:"environment,omitempty"`
	Roles       []RoleReference `yaml:"roles,omitempty"` // NEW: List of roles to execute
	// BaseDir is the directory of the file the play came from (a playbook
	// it was imported from): its relative paths start there
	BaseDir     string  `yaml:"-" json:"-"`
	RoleObjects []*Role `yaml:"-" json:"-"` // NEW: Loaded role objects (internal)
}

// Playbook represents a complete playbook
type Playbook struct {
	Name     string                 `yaml:"name"`
	Plays    []Play                 `yaml:"plays"`
	Vars     map[string]interface{} `yaml:"vars,omitempty"`
	FilePath string                 `yaml:"-" json:"-"`
}

// UnmarshalYAML implements custom YAML unmarshaling for Playbook
// Supports both formats:
// 1. Structured: name: ..., plays: [...]
// 2. Direct list: [- hosts: ..., name: ..., tasks: ...]
func (pb *Playbook) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// A list is the Ansible format: its errors are the playbook's errors
	// (an unknown with_ in a task), not a reason to try the other format
	var plays []Play
	var list []interface{}
	isList := unmarshal(&list) == nil
	if err := unmarshal(&plays); isList && err != nil {
		return err
	} else if err == nil && len(plays) > 0 {
		// Successfully unmarshaled as list - generate playbook name from first play
		pb.Plays = plays
		if plays[0].Name != "" {
			pb.Name = plays[0].Name + " (playbook)"
		} else {
			pb.Name = "Generated Playbook"
		}
		return nil
	}

	// Fall back to structured format
	type playbookAlias Playbook
	if err := unmarshal((*playbookAlias)(pb)); err != nil {
		return err
	}

	return nil
}

// ChangedHost: the task changed the host and did not only plan to, so a
// rollback has something to undo
func (t *TaskResult) ChangedHost() bool {
	return !t.Checked && (t.Changed && (!t.Failed || t.Before != nil) || t.ChangedEarlier)
}

// Settle waits for the background task this result has launched and takes over
// what a rollback and the managed state need from it
func (t *TaskResult) Settle(ctx context.Context) {
	if t.Job == nil {
		return
	}
	done, ok := t.Job(ctx)
	if !ok {
		return
	}
	t.Before, t.ChangedEarlier, t.Job = done.Before, false, nil
	if done.Seq != 0 {
		t.Seq = done.Seq
	}
	// a task that failed or was skipped claims nothing
	t.ModuleFailed = done.Failed || done.Skipped
	if !t.ModuleFailed {
		t.Resources = done.Resources
	}
	// a task that changed nothing leaves nothing to undo
	t.Checked = t.Checked || !done.ChangedHost()
}

// TaskResult represents the result of task execution
type TaskResult struct {
	// ShowDiff: diff: true of the task, its change is printed without --diff
	ShowDiff bool `yaml:"-" json:"-"`
	// Target holds credentials. Only the name and connection type may be saved.
	Target     *Host  `json:"-" yaml:"-"`
	Connection string `json:"-" yaml:"-"` // saved type for orphan cleanup
	UndoUser   string `json:"-" yaml:"-"` // saved login of the play for orphan cleanup
	UndoPort   int    `json:"-" yaml:"-"` // and its port
	// Before is what a file module found before changing it (for rollback);
	// kept out of every output
	Before map[string]interface{} `json:"-" yaml:"-"`
	// Seq orders the changes of all hosts of the process: a delegate may be
	// changed for several of them. 0: not known
	Seq      int64  `json:"-" yaml:"-"`
	TaskName string `json:"task_name"`
	Host     string `json:"host"`
	Module   string `json:"module"`
	Success  bool   `json:"success"`
	Failed   bool   `json:"failed"`
	Changed  bool   `json:"changed"`
	Skipped  bool   `json:"skipped"`
	// Ignored: the task failed, but ignore_errors or a rescue section handled it
	Ignored bool `json:"ignored,omitempty"`
	// Checked: the task ran in check mode, Changed says what it would do
	Checked bool `json:"-" yaml:"-"`
	// ChangedEarlier: an attempt before the last one changed the host, Before
	// is what it found
	ChangedEarlier bool `json:"-" yaml:"-"`
	// Job waits for a background task (poll: 0) and returns its result: this
	// launch stands for the change the task makes
	Job func(context.Context) (TaskResult, bool) `json:"-" yaml:"-"`
	// RolledBack: a failed batch's rollback has undone this change
	RolledBack bool `json:"rolled_back,omitempty"`
	// Keep the execution target and outcome before failed_when for cleanup.
	Delegate     string `json:"-" yaml:"-"`
	ModuleFailed bool   `json:"-" yaml:"-"`
	Dynamic      bool   `json:"-" yaml:"-"`
	// TaskKey identifies the task that claimed Resources.
	TaskKey   string                 `json:"task_key,omitempty"`
	Resources []ManagedResource      `json:"resources,omitempty"`
	Output    map[string]interface{} `json:"output"`
	Error     string                 `json:"error,omitempty"`
	Notify    []string               `json:"notify,omitempty"`
	Duration  time.Duration          `json:"duration_ms"` // Store as milliseconds for JSON compatibility
	Timestamp time.Time              `json:"timestamp"`
}

// ManagedResource is something a task keeps in a state on the host: a file,
// a package, a service, a user or a group
type ManagedResource struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	// Absent: the task makes sure it is not there (it claims nothing)
	Absent bool `json:"absent,omitempty"`
	// Tree: a directory was copied into it, file by file; the files are not named
	Tree bool `json:"-" yaml:"-"`
	// PreventDestroy: never removed or restored, only forgotten
	PreventDestroy bool `json:"prevent_destroy,omitempty"`
	// Before is the resource as the task found it (nil in check mode)
	Before map[string]interface{} `json:"-" yaml:"-"`
}

// MarshalJSON implements custom JSON marshaling for TaskResult
func (tr TaskResult) MarshalJSON() ([]byte, error) {
	type Alias TaskResult
	return json.Marshal(&struct {
		Duration int64 `json:"duration_ms"`
		*Alias
	}{
		Duration: tr.Duration.Milliseconds(),
		Alias:    (*Alias)(&tr),
	})
}

// UnmarshalJSON implements custom JSON unmarshaling for TaskResult
func (tr *TaskResult) UnmarshalJSON(data []byte) error {
	type Alias TaskResult
	aux := &struct {
		Duration int64 `json:"duration_ms"`
		*Alias
	}{
		Alias: (*Alias)(tr),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	tr.Duration = time.Duration(aux.Duration) * time.Millisecond
	return nil
}

// PlayResult represents the result of play execution
type PlayResult struct {
	Name      string        `json:"name"`
	PlayName  string        `json:"play_name"`
	Host      string        `json:"host"`
	Hosts     []HostResult  `json:"hosts"`
	Tasks     []TaskResult  `json:"tasks"`
	Success   bool          `json:"success"`
	Duration  time.Duration `json:"duration_ms"` // Store as milliseconds for JSON compatibility
	StartTime time.Time     `json:"start_time"`
	EndTime   time.Time     `json:"end_time"`
}

// MarshalJSON implements custom JSON marshaling for PlayResult
func (pr PlayResult) MarshalJSON() ([]byte, error) {
	type Alias PlayResult
	return json.Marshal(&struct {
		Duration int64 `json:"duration_ms"`
		*Alias
	}{
		Duration: pr.Duration.Milliseconds(),
		Alias:    (*Alias)(&pr),
	})
}

// UnmarshalJSON implements custom JSON unmarshaling for PlayResult
func (pr *PlayResult) UnmarshalJSON(data []byte) error {
	type Alias PlayResult
	aux := &struct {
		Duration int64 `json:"duration_ms"`
		*Alias
	}{
		Alias: (*Alias)(pr),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	pr.Duration = time.Duration(aux.Duration) * time.Millisecond
	return nil
}

// HostResult represents the result for a specific host
type HostResult struct {
	Host    string       `json:"host"`
	Tasks   []TaskResult `json:"tasks"`
	Success bool         `json:"success"`
	Failed  bool         `json:"failed"`
}

// ExecutionMetadata holds execution context information
type ExecutionMetadata struct {
	User        string                 `json:"user"`        // User who ran the playbook
	Hostname    string                 `json:"hostname"`    // Machine hostname
	WorkingDir  string                 `json:"working_dir"` // Working directory
	Environment map[string]string      `json:"environment"` // Environment variables
	Tags        []string               `json:"tags"`        // Applied tags
	ExtraVars   map[string]interface{} `json:"extra_vars"`  // Extra variables passed
}

// State represents saved state
type State struct {
	Version    int                    `json:"version"` // Schema version for migrations (default: 1)
	LastRun    time.Time              `json:"last_run"`
	Playbook   string                 `json:"playbook"`
	Results    []PlayResult           `json:"results"`
	Variables  map[string]interface{} `json:"variables"`
	Checksums  map[string]string      `json:"checksums"`
	Metadata   *ExecutionMetadata     `json:"metadata,omitempty"`   // Execution context info
	Compressed bool                   `json:"compressed,omitempty"` // Is the state compressed
}

// Module represents a module interface
type Module interface {
	Execute(ctx context.Context, host Host, args map[string]interface{}) (TaskResult, error)
	Validate(args map[string]interface{}) error
	GetName() string
	GetDescription() string
}

// TaskState represents the state of a single task
type TaskState struct {
	TaskID    string                 `json:"task_id"`
	TaskName  string                 `json:"task_name"`
	Host      string                 `json:"host"`
	Module    string                 `json:"module"`
	Args      map[string]interface{} `json:"args"`
	Result    TaskResult             `json:"result"`
	LastRun   time.Time              `json:"last_run"`
	Checksum  string                 `json:"checksum"`
	Variables map[string]interface{} `json:"variables"`
}

// ExecutionContext holds context for task execution
type ExecutionContext struct {
	Variables      map[string]interface{} `json:"variables"`
	Facts          map[string]interface{} `json:"facts"`
	Hostvars       map[string]interface{} `json:"hostvars"`
	GroupVars      map[string]interface{} `json:"group_vars"`
	PlayVars       map[string]interface{} `json:"play_vars"`
	TaskVars       map[string]interface{} `json:"task_vars"`
	RegisteredVars map[string]interface{} `json:"registered_vars"`
	Host           *Host                  `json:"host,omitempty"`
	Task           *Task                  `json:"task,omitempty"`
}

// ProgressInfo represents progress information
type ProgressInfo struct {
	Total       int           `json:"total"`
	Completed   int           `json:"completed"`
	Failed      int           `json:"failed"`
	Skipped     int           `json:"skipped"`
	CurrentTask string        `json:"current_task"`
	CurrentHost string        `json:"current_host"`
	StartTime   time.Time     `json:"start_time"`
	Duration    time.Duration `json:"duration"`
}

// RetryInfo holds retry configuration
type RetryInfo struct {
	Attempts    int           `json:"attempts"`
	MaxAttempts int           `json:"max_attempts"`
	Delay       time.Duration `json:"delay"`
	LastError   string        `json:"last_error,omitempty"`
}

// ConditionResult represents the result of condition evaluation
type ConditionResult struct {
	Condition string `json:"condition"`
	Result    bool   `json:"result"`
	Error     string `json:"error,omitempty"`
}

// TemplateResult represents the result of template rendering
type TemplateResult struct {
	Original string `json:"original"`
	Rendered string `json:"rendered"`
	Error    string `json:"error,omitempty"`
}

// CacheEntry represents a cache entry
type CacheEntry struct {
	Key       string        `json:"key"`
	Value     interface{}   `json:"value"`
	CreatedAt time.Time     `json:"created_at"`
	ExpiresAt time.Time     `json:"expires_at"`
	TTL       time.Duration `json:"ttl_ms"` // Store as milliseconds for JSON compatibility
}

// MarshalJSON implements custom JSON marshaling for CacheEntry
func (ce CacheEntry) MarshalJSON() ([]byte, error) {
	type Alias CacheEntry
	return json.Marshal(&struct {
		TTL int64 `json:"ttl_ms"`
		*Alias
	}{
		TTL:   ce.TTL.Milliseconds(),
		Alias: (*Alias)(&ce),
	})
}

// UnmarshalJSON implements custom JSON unmarshaling for CacheEntry
func (ce *CacheEntry) UnmarshalJSON(data []byte) error {
	type Alias CacheEntry
	aux := &struct {
		TTL int64 `json:"ttl_ms"`
		*Alias
	}{
		Alias: (*Alias)(ce),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	ce.TTL = time.Duration(aux.TTL) * time.Millisecond
	return nil
}

// AuditEntry represents an audit log entry
type AuditEntry struct {
	ID        string                 `json:"id"`
	Timestamp time.Time              `json:"timestamp"`
	Type      string                 `json:"type"` // task_start, task_end, playbook_start, playbook_end
	User      string                 `json:"user"`
	Host      string                 `json:"host"`
	Task      string                 `json:"task,omitempty"`
	Playbook  string                 `json:"playbook,omitempty"`
	Result    *TaskResult            `json:"result,omitempty"`
	Duration  time.Duration          `json:"duration_ms,omitempty"` // Store as milliseconds for JSON compatibility
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
}

// MarshalJSON implements custom JSON marshaling for AuditEntry
func (ae AuditEntry) MarshalJSON() ([]byte, error) {
	type Alias AuditEntry
	durationMS := int64(0)
	if ae.Duration != 0 {
		durationMS = ae.Duration.Milliseconds()
	}
	return json.Marshal(&struct {
		Duration int64 `json:"duration_ms,omitempty"`
		*Alias
	}{
		Duration: durationMS,
		Alias:    (*Alias)(&ae),
	})
}

// UnmarshalJSON implements custom JSON unmarshaling for AuditEntry
func (ae *AuditEntry) UnmarshalJSON(data []byte) error {
	type Alias AuditEntry
	aux := &struct {
		Duration int64 `json:"duration_ms,omitempty"`
		*Alias
	}{
		Alias: (*Alias)(ae),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Duration != 0 {
		ae.Duration = time.Duration(aux.Duration) * time.Millisecond
	}
	return nil
}

// PlaybookResult represents the result of playbook execution
type PlaybookResult struct {
	ExecutionID  string                 `json:"execution_id,omitempty"`
	Name         string                 `json:"name"`
	Success      bool                   `json:"success"`
	Failed       bool                   `json:"failed"`
	PlayResults  []PlayResult           `json:"play_results"`
	Plays        []PlayResult           `json:"plays"`
	TotalTasks   int                    `json:"total_tasks"`
	SuccessTasks int                    `json:"success_tasks"`
	FailedTasks  int                    `json:"failed_tasks"`
	SkippedTasks int                    `json:"skipped_tasks"`
	ChangedTasks int                    `json:"changed_tasks"`
	Duration     time.Duration          `json:"duration_ms"` // Store as milliseconds for JSON compatibility
	StartTime    time.Time              `json:"start_time"`
	EndTime      time.Time              `json:"end_time"`
	Variables    map[string]interface{} `json:"variables,omitempty"`
	Stats        map[string]interface{} `json:"stats,omitempty"`
	Error        string                 `json:"error,omitempty"`
	// Rollout reports the batches of plays with health checks or rollback
	Rollout []BatchReport `json:"rollout,omitempty"`
	// RolledBack: a batch was unhealthy and its changes were undone
	RolledBack bool `json:"rolled_back,omitempty"`
	// Kept explains why cleanup was deferred.
	Kept    []string        `json:"kept,omitempty"`
	Orphans []ManagedOrphan `json:"orphans,omitempty"`
}

// ManagedOrphan is a resource that left the playbook, with what happens to
// it: destroy (onigirazu created it), restore (back to how it was) or forget
type ManagedOrphan struct {
	Host   string `json:"host"`
	Type   string `json:"type"`
	ID     string `json:"id"`
	Task   string `json:"task,omitempty"`
	Action string `json:"action"`
}

// BatchReport is how one batch of a rollout went
type BatchReport struct {
	Play           string   `json:"play"`
	Batch          int      `json:"batch"`
	Batches        int      `json:"batches"`
	Hosts          []string `json:"hosts"`
	Canary         bool     `json:"canary,omitempty"`
	Healthy        bool     `json:"healthy"`
	UnhealthyHosts []string `json:"unhealthy_hosts,omitempty"`
	Reason         string   `json:"reason,omitempty"`
	RolledBack     bool     `json:"rolled_back,omitempty"`
	Undone         int      `json:"undone,omitempty"`
	Irreversible   []string `json:"irreversible,omitempty"`
	RollbackErrors []string `json:"rollback_errors,omitempty"`
	// HealthyAfterRollback: the health checks pass again after the rollback
	HealthyAfterRollback *bool `json:"healthy_after_rollback,omitempty"`
}

// MarshalJSON implements custom JSON marshaling for PlaybookResult
func (pbr PlaybookResult) MarshalJSON() ([]byte, error) {
	type Alias PlaybookResult
	return json.Marshal(&struct {
		Duration int64 `json:"duration_ms"`
		*Alias
	}{
		Duration: pbr.Duration.Milliseconds(),
		Alias:    (*Alias)(&pbr),
	})
}

// UnmarshalJSON implements custom JSON unmarshaling for PlaybookResult
func (pbr *PlaybookResult) UnmarshalJSON(data []byte) error {
	type Alias PlaybookResult
	aux := &struct {
		Duration int64 `json:"duration_ms"`
		*Alias
	}{
		Alias: (*Alias)(pbr),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	pbr.Duration = time.Duration(aux.Duration) * time.Millisecond
	return nil
}

// Loop represents loop configuration for tasks
type Loop struct {
	Items    []interface{} `yaml:"items,omitempty" json:"items,omitempty"`
	Variable string        `yaml:"var,omitempty" json:"var,omitempty"`
	Index    string        `yaml:"index,omitempty" json:"index,omitempty"`
	Range    string        `yaml:"range,omitempty" json:"range,omitempty"`
	// Expr is an expression that yields the items, evaluated per host:
	// loop: "{{ result.stdout_lines }}"
	Expr string `yaml:"expr,omitempty" json:"expr,omitempty"`
	// Lookup and Terms: with_<lookup> takes its items from that lookup
	// with these terms, rendered per host (with_nested, with_file, ...)
	Lookup string      `yaml:"lookup,omitempty" json:"lookup,omitempty"`
	Terms  interface{} `yaml:"terms,omitempty" json:"terms,omitempty"`
	// FlattenOnce: with_items expands items that are lists, one level
	FlattenOnce bool `yaml:"flatten_once,omitempty" json:"flatten_once,omitempty"`
}

// WithLookups are the with_<name> loops besides with_items, with_list,
// with_dict and with_sequence: each takes its items from the lookup of
// that name
var WithLookups = map[string]bool{
	"nested": true, "together": true, "subelements": true, "indexed_items": true,
	"random_choice": true, "file": true, "fileglob": true, "first_found": true,
	"lines": true, "env": true, "template": true, "pipe": true,
}

// Group represents a host group
type Group struct {
	// FileVars are the variables of Vars that come from group_vars files, one
	// map for each directory in the order they are read (nil where it has none).
	// They override the variables in the inventory, those of its child groups too.
	FileVars []map[string]interface{} `yaml:"-" json:"-"`
	// KeptChildren are the children only an earlier inventory source lists.
	KeptChildren map[string]bool        `yaml:"-" json:"-"`
	Name         string                 `yaml:"name" json:"name"`
	Hosts        map[string]*Host       `yaml:"hosts,omitempty" json:"hosts,omitempty"`
	Children     []string               `yaml:"children,omitempty" json:"children,omitempty"`
	Variables    map[string]interface{} `yaml:"vars,omitempty" json:"vars,omitempty"`
	Vars         map[string]interface{} `yaml:"-" json:"-"` // Alias for Variables
}

// Role represents a reusable role
type Role struct {
	// Dependencies are expanded in execution order by the playbook parser.
	Dependencies []*Role `yaml:"-" json:"-"`
	Environment  any     `yaml:"-" json:"-"`

	Name        string                 `yaml:"name"`
	Path        string                 // Filesystem path
	Description string                 `yaml:"description"`
	Version     string                 `yaml:"version"`
	Author      string                 `yaml:"author"`
	Tasks       []Task                 `yaml:"tasks"`
	Handlers    []Task                 `yaml:"handlers"`
	Defaults    map[string]interface{} `yaml:"defaults"`
	Vars        map[string]interface{} `yaml:"vars"`
	Files       map[string]string      // Built-in files: filename -> content
	Templates   map[string]string      // Built-in templates: filename -> content
	Meta        RoleMeta               `yaml:"meta"`
	PreTasks    []Task                 `yaml:"pre_tasks"`
	PostTasks   []Task                 `yaml:"post_tasks"`
	// Params are the variables given with the role in the play
	// ("- role: web" + "port: 80"); they win over the role's own vars
	Params map[string]interface{} `yaml:"-" json:"-"`
}

// RoleMeta contains role metadata
type RoleMeta struct {
	Dependencies        []RoleDependency        `yaml:"dependencies"`
	MinVersion          string                  `yaml:"min_version"`
	MaxVersion          string                  `yaml:"max_version"`
	Tags                []string                `yaml:"tags"`
	Platforms           []string                `yaml:"platforms"`
	Parameters          map[string]ParameterDef `yaml:"parameters,omitempty"`            // Role parameter schema
	CrossParameterRules []CrossParameterRule    `yaml:"cross_parameter_rules,omitempty"` // Cross-parameter validation rules
	SchemaVersion       int                     `yaml:"schema_version,omitempty"`        // Current schema version (default: 1)
	Migrations          []SchemaMigration       `yaml:"migrations,omitempty"`            // Schema migrations
}

// RoleDependency specifies a role dependency
type RoleDependency struct {
	Environment any                    `yaml:"environment,omitempty"`
	Name        string                 `yaml:"name"`
	Vars        map[string]interface{} `yaml:"vars,omitempty"`
}

// RoleReference is used in playbooks to reference roles
type RoleReference struct {
	Environment any                    `yaml:"environment,omitempty"`
	Name        string                 `yaml:"name"`
	Vars        map[string]interface{} `yaml:"vars"`
	Path        string                 `yaml:"path"`
	Tags        []string               `yaml:"tags"`
	When        string                 `yaml:"when,omitempty"` // Conditional execution
}

// TaskDefaults supplies the lowest precedence settings for this play.
func (p *Play) TaskDefaults() Task {
	return Task{CheckMode: p.CheckMode, ShowDiff: p.ShowDiff, NoLog: p.NoLog, IgnoreUnreachable: p.IgnoreUnreachable, Timeout: p.Timeout}
}

// InheritDefaults preserves explicit false and zero on a task or nested block.
func (t *Task) InheritDefaults(parent *Task) {
	if t.CheckMode == nil {
		t.CheckMode = parent.CheckMode
	}
	if t.ShowDiff == nil {
		t.ShowDiff = parent.ShowDiff
	}
	if !t.NoLogSet && !t.NoLog {
		t.NoLog, t.NoLogSet = parent.NoLog, parent.NoLogSet
	}
	if !t.IgnoreUnreachableSet && !t.IgnoreUnreachable {
		t.IgnoreUnreachable, t.IgnoreUnreachableSet = parent.IgnoreUnreachable, parent.IgnoreUnreachableSet
	}
	if !t.TimeoutSet && t.Timeout == 0 {
		t.Timeout, t.TimeoutSet = parent.Timeout, parent.TimeoutSet
	}
}

// keywordBool also takes 0 and 1. Templates of no_log and diff are not
// rendered, the output is hidden whatever they would say.
func keywordBool(key string, raw any) (bool, bool) {
	s := fmt.Sprint(raw)
	templated := strings.Contains(s, "{{") || strings.Contains(s, "{%")
	if s == "0" || s == "1" || key == "no_log" && templated {
		return s != "0", true
	}
	if key == "diff" && templated {
		return false, true
	}
	return yamlBool(raw)
}

var playKeys = func() map[string]bool {
	keys := map[string]bool{}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[Play]()) {
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if name != "-" && name != "" {
			keys[name] = true
		}
	}
	return keys
}()

// Decode the merged mapping before checking keys. Keep the original nodes
// for task arguments and leave anchors untouched for subsequent plays.
func (p *Play) UnmarshalYAML(value *yaml.Node) error {
	var fields map[string]yaml.Node
	if err := value.Decode(&fields); err != nil {
		return err
	}
	type plain Play
	p.GatherFacts = true
	for _, key := range []string{"import_playbook", "ansible.builtin.import_playbook"} {
		if _, ok := fields[key]; ok {
			item := *value
			item.Content = slices.Clone(value.Content)
			tagsAsList(&item)
			return item.Decode((*plain)(p))
		}
	}
	node := yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	var unsupported []string
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		val := fields[key]
		if val.Kind == yaml.AliasNode {
			val = *val.Alias
		}
		// an empty value is the default, as in Ansible
		if val.Tag == "!!null" && key != "hosts" && key != "become" && playKeys[key] {
			continue
		}
		switch key {
		case "collections":
			continue
		case "become_exe", "become_flags", "debugger", "fact_path", "gather_subset", "gather_timeout", "module_defaults", "order", "run_once", "validate_argspec", "vars_prompt":
			// "never" and "inventory" are what happens anyway
			if (key != "debugger" || val.Value != "never") && (key != "order" || val.Value != "inventory") {
				unsupported = append(unsupported, key)
			}
			continue
		case "hosts":
			if val.Kind == yaml.SequenceNode {
				var parts []string
				if err := val.Decode(&parts); err != nil {
					return err
				}
				val.SetString(strings.Join(parts, ","))
			}
		case "timeout":
			var raw any
			if err := val.Decode(&raw); err != nil {
				return err
			}
			d, ok := durationValue(raw)
			if !ok || d < 0 {
				return fmt.Errorf("line %d: timeout must be a non-negative duration or number of seconds", val.Line)
			}
			p.Timeout = d
			continue
		case "become", "check_mode", "diff", "no_log", "ignore_unreachable":
			var raw any
			if err := val.Decode(&raw); err != nil {
				return err
			}
			v, ok := yamlBool(raw)
			if key != "become" {
				v, ok = keywordBool(key, raw)
			}
			if !ok {
				if expr, templated := raw.(string); key == "become" && templated && strings.Contains(expr, "{{") {
					p.BecomeExpr = expr
					continue
				}
				return fmt.Errorf("line %d: %s: value is not a boolean", val.Line, key)
			}
			val = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(v)}
		default:
			if !playKeys[key] {
				line := val.Line
				for i := 0; i < len(value.Content); i += 2 {
					if value.Content[i].Value == key {
						line = value.Content[i].Line
						break
					}
				}
				return fmt.Errorf("line %d: '%s' is not a valid attribute for a play", line, key)
			}
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &val)
	}
	tagsAsList(&node)
	if err := node.Decode((*plain)(p)); err != nil {
		return err
	}
	for _, key := range unsupported {
		p.Warnings = append(p.Warnings, fmt.Sprintf("play %q: %s is not supported and has no effect", p.Name, key))
	}
	for _, list := range [][]Task{p.PreTasks, p.Tasks, p.PostTasks, p.Handlers, p.HealthCheck} {
		p.AddTaskWarnings(list)
	}
	return nil
}

// AddTaskWarnings collects warnings before include tasks are replaced.
func (p *Play) AddTaskWarnings(tasks []Task) {
	for i := range tasks {
		t := &tasks[i]
		p.Warnings = append(p.Warnings, t.Warnings...)
		p.AddTaskWarnings(t.Block)
		p.AddTaskWarnings(t.Rescue)
		p.AddTaskWarnings(t.Always)
	}
}

// UnmarshalYAML accepts the Ansible forms of a role reference: a bare name
// ("- common"), "role:" as an alias of "name:", and role variables given
// directly next to the name
func (r *RoleReference) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		r.Name = value.Value
		return nil
	}
	tagsAsList(value)
	var raw map[string]interface{}
	if err := value.Decode(&raw); err != nil {
		return err
	}
	type plain RoleReference
	var p plain
	if err := value.Decode(&p); err != nil {
		return err
	}
	*r = RoleReference(p)
	if r.Name == "" {
		r.Name, _ = raw["role"].(string)
	}
	for k, v := range raw {
		switch k {
		case "name", "role", "vars", "path", "tags", "when", "environment":
			continue
		}
		if r.Vars == nil {
			r.Vars = make(map[string]interface{})
		}
		r.Vars[k] = v
	}
	return nil
}

// UnmarshalYAML accepts a dependency in meta/main.yml the ways Ansible does:
// a bare role name, "role:" or "name:", and role variables next to it
func (d *RoleDependency) UnmarshalYAML(value *yaml.Node) error {
	var ref RoleReference
	if err := ref.UnmarshalYAML(value); err != nil {
		return err
	}
	d.Name, d.Vars, d.Environment = ref.Name, ref.Vars, ref.Environment
	return nil
}

// ConditionalRequirement specifies when a parameter is required
type ConditionalRequirement struct {
	Condition   string `yaml:"condition"`             // Condition expression (e.g., "enable_auth=true")
	Description string `yaml:"description,omitempty"` // Why this parameter is required under condition
	ErrorMsg    string `yaml:"error,omitempty"`       // Custom error message
}

// CustomValidationRule defines a custom validation function for a parameter
type CustomValidationRule struct {
	Name        string      `yaml:"name"`                  // Validator name (e.g., "file_readable", "custom_check")
	Description string      `yaml:"description,omitempty"` // What this validator checks
	ErrorMsg    string      `yaml:"error,omitempty"`       // Custom error message
	Timeout     interface{} `yaml:"timeout,omitempty"`     // Timeout in milliseconds (default: 5000)
	Config      interface{} `yaml:"config,omitempty"`      // Validator-specific configuration
}

// ParameterDef defines a role parameter schema
type ParameterDef struct {
	Type                   string                  `yaml:"type"`                    // Parameter type: string, integer, boolean, array, object
	Required               bool                    `yaml:"required"`                // Whether parameter is always required
	ConditionalRequirement *ConditionalRequirement `yaml:"required_when,omitempty"` // Conditional requirement
	Default                interface{}             `yaml:"default,omitempty"`       // Default value
	Description            string                  `yaml:"description,omitempty"`   // Parameter description
	Constraints            ParameterConstraints    `yaml:"constraints,omitempty"`   // Type-specific constraints
	Validators             []CustomValidationRule  `yaml:"validators,omitempty"`    // Custom validators
}

// ParameterConstraints holds type-specific validation constraints
type ParameterConstraints struct {
	// For string type
	Pattern   string        `yaml:"pattern,omitempty"`    // Regex pattern
	MinLength int           `yaml:"min_length,omitempty"` // Minimum length
	MaxLength int           `yaml:"max_length,omitempty"` // Maximum length
	Enum      []interface{} `yaml:"enum,omitempty"`       // Allowed values

	// For numeric types (integer, float)
	Minimum    interface{} `yaml:"minimum,omitempty"`     // Minimum value
	Maximum    interface{} `yaml:"maximum,omitempty"`     // Maximum value
	MultipleOf interface{} `yaml:"multiple_of,omitempty"` // Value must be multiple of this

	// For array type
	ItemsType   string `yaml:"items_type,omitempty"`   // Type of array items: string, integer, etc.
	MinItems    int    `yaml:"min_items,omitempty"`    // Minimum array length
	MaxItems    int    `yaml:"max_items,omitempty"`    // Maximum array length
	UniqueItems bool   `yaml:"unique_items,omitempty"` // Array items must be unique

	// For object type
	RequiredFields []string `yaml:"required_fields,omitempty"` // Required object fields
}

// ParameterValidationError represents a parameter validation error
type ParameterValidationError struct {
	Parameter string      // Parameter name
	Error     string      // Error message
	Value     interface{} // The invalid value
}

// ValidationResult holds the result of parameter validation
type ValidationResult struct {
	Valid            bool
	Errors           []ParameterValidationError
	CrossParamErrors []CrossParameterValidationError `json:"cross_param_errors,omitempty"`
}

// CrossParameterRule defines a rule that validates multiple parameters together
type CrossParameterRule struct {
	Rule        string `yaml:"rule"`                  // The rule expression (e.g., "port=80 && service=http")
	Description string `yaml:"description,omitempty"` // Human-readable description
	ErrorMsg    string `yaml:"error"`                 // Error message when rule is violated
	Severity    string `yaml:"severity,omitempty"`    // "error" or "warning" (default: "error")
}

// CrossParameterValidationError represents a cross-parameter validation error
type CrossParameterValidationError struct {
	Rule     string                 `json:"rule"`      // The rule that failed
	Error    string                 `json:"error"`     // Error message
	ErrorMsg string                 `json:"error_msg"` // Custom error message from rule
	Details  map[string]interface{} `json:"details"`   // Details about the violation
}

// MigrationRuleType represents the type of migration rule
type MigrationRuleType string

const (
	MigrationRuleTypeRename     MigrationRuleType = "rename"
	MigrationRuleTypeTransform  MigrationRuleType = "transform"
	MigrationRuleTypeDeprecate  MigrationRuleType = "deprecate"
	MigrationRuleTypeRemove     MigrationRuleType = "remove"
	MigrationRuleTypeAddDefault MigrationRuleType = "add_default"
)

// MigrationRule defines a single schema migration rule
type MigrationRule struct {
	Type        MigrationRuleType      `yaml:"type"`        // Type of migration rule
	OldParam    string                 `yaml:"old_param"`   // Old parameter name (for rename)
	NewParam    string                 `yaml:"new_param"`   // New parameter name (for rename/transform)
	FromType    string                 `yaml:"from_type"`   // Original type (for transform)
	ToType      string                 `yaml:"to_type"`     // New type (for transform)
	Description string                 `yaml:"description"` // Migration description
	Default     interface{}            `yaml:"default"`     // Default value for new parameter
	Transformer map[string]interface{} `yaml:"transformer"` // Custom transformation rules
	Reason      string                 `yaml:"reason"`      // Why this migration was needed
}

// SchemaMigration defines migration rules from one version to another
type SchemaMigration struct {
	From  int             `yaml:"from"`            // From schema version
	To    int             `yaml:"to"`              // To schema version
	Rules []MigrationRule `yaml:"rules"`           // Migration rules
	Notes string          `yaml:"notes,omitempty"` // Migration notes
	Date  string          `yaml:"date,omitempty"`  // Migration date
	Error string          `yaml:"error,omitempty"` // Error message if failed
}

// SchemaVersionInfo holds information about schema versioning
type SchemaVersionInfo struct {
	Current    int               `yaml:"current"`              // Current schema version
	Supported  []int             `yaml:"supported"`            // Supported versions
	Migrations []SchemaMigration `yaml:"migrations,omitempty"` // Available migrations
	Deprecated bool              `yaml:"deprecated"`           // Whether current version is deprecated
}

// MigrationError represents a migration error
type MigrationError struct {
	From    int
	To      int
	Error   string
	Details map[string]interface{}
}

// conditionValue reads when/until/changed_when/failed_when: a string, a
// boolean, or a list whose items must all hold
func conditionValue(v interface{}) string {
	switch c := v.(type) {
	case string:
		return c
	case bool:
		return strconv.FormatBool(c)
	case []interface{}:
		parts := make([]string, 0, len(c))
		for _, item := range c {
			if cond := conditionValue(item); cond != "" {
				parts = append(parts, "("+cond+")")
			}
		}
		return strings.Join(parts, " and ")
	}
	return ""
}

// durationValue reads a duration written as "5s" or as a number of seconds
func durationValue(v interface{}) (time.Duration, bool) {
	switch d := v.(type) {
	case string:
		if parsed, err := time.ParseDuration(d); err == nil {
			return parsed, true
		}
		if secs, err := strconv.ParseFloat(strings.TrimSpace(d), 64); err == nil {
			return time.Duration(secs * float64(time.Second)), true
		}
	case int:
		return time.Duration(d) * time.Second, true
	case float64:
		return time.Duration(d * float64(time.Second)), true
	}
	return 0, false
}

// yamlBool reads a boolean task keyword: YAML true/false, or the yes/no,
// on/off strings Ansible playbooks use (YAML 1.2 keeps them as strings)
func yamlBool(v interface{}) (bool, bool) {
	switch b := v.(type) {
	case bool:
		return b, true
	case string:
		switch strings.ToLower(b) {
		case "yes", "true", "on", "y":
			return true, true
		case "no", "false", "off", "n":
			return false, true
		}
	}
	return false, false
}

// sequenceItems expands a with_sequence spec into its items (strings, as
// Ansible gives them)
func sequenceItems(spec string) ([]interface{}, error) {
	if strings.Contains(spec, "{{") {
		return nil, fmt.Errorf("templated bounds are not supported; use loop: \"{{ range(a, b) | list }}\"")
	}
	start, end, stride, count, format := 1, 0, 1, -1, "%d"
	for _, word := range strings.Fields(spec) {
		k, v, ok := strings.Cut(word, "=")
		if !ok {
			return nil, fmt.Errorf("expected key=value, got %q", word)
		}
		if k == "format" {
			format = v
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		switch k {
		case "start":
			start = n
		case "end":
			end = n
		case "stride":
			stride = n
		case "count":
			count = n
		default:
			return nil, fmt.Errorf("unknown key %q", k)
		}
	}
	if count >= 0 {
		end = start + (count-1)*stride
	}
	if stride == 0 {
		return nil, fmt.Errorf("stride is 0")
	}
	var items []interface{}
	for i := start; (stride > 0 && i <= end) || (stride < 0 && i >= end); i += stride {
		items = append(items, fmt.Sprintf(format, i))
	}
	return items, nil
}

// tagsAsList turns "tags: a, b" of a mapping node into the list [a, b]
func tagsAsList(value *yaml.Node) {
	if value.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(value.Content); i += 2 {
		key, val := value.Content[i], value.Content[i+1]
		if key.Value != "tags" || val.Kind != yaml.ScalarNode {
			continue
		}
		list := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, tag := range strings.Split(val.Value, ",") {
			if tag = strings.TrimSpace(tag); tag != "" {
				list.Content = append(list.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: tag})
			}
		}
		value.Content[i+1] = list
	}
}

// sortedKeys is the keys of a set in order
func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// ArgumentSpecOptions turns the options of an Ansible argument spec
// (meta/argument_specs.yml: type str/int/float/bool/list/dict/path,
// required, default, choices, description) into the parameter schema the
// validator reads
func ArgumentSpecOptions(options map[string]interface{}) map[string]ParameterDef {
	types := map[string]string{"str": "string", "string": "string", "path": "string", "raw": "string",
		"int": "integer", "integer": "integer", "float": "number", "bool": "boolean", "boolean": "boolean",
		"list": "array", "dict": "object", "jsonarg": "string", "bits": "integer", "bytes": "integer"}
	out := make(map[string]ParameterDef, len(options))
	for name, raw := range options {
		spec, _ := raw.(map[string]interface{})
		def := ParameterDef{Type: "string"}
		if t, ok := spec["type"].(string); ok {
			if mapped, known := types[t]; known {
				def.Type = mapped
			}
		}
		if r, ok := spec["required"].(bool); ok {
			def.Required = r
		}
		if d, ok := spec["default"]; ok {
			def.Default = d
		}
		if d, ok := spec["description"].(string); ok {
			def.Description = d
		} else if list, ok := spec["description"].([]interface{}); ok && len(list) > 0 {
			def.Description = fmt.Sprint(list[0])
		}
		if choices, ok := spec["choices"].([]interface{}); ok {
			def.Constraints.Enum = choices
		}
		out[name] = def
	}
	return out
}

// ArgumentSpecsEntry is the options of one entry point of an argument_specs
// map ("main" by default)
func ArgumentSpecsEntry(specs map[string]interface{}, entry string) map[string]interface{} {
	if specs == nil {
		return nil
	}
	if e, ok := specs[entry].(map[string]interface{}); ok {
		if opts, ok := e["options"].(map[string]interface{}); ok {
			return opts
		}
		return nil
	}
	// a bare options map (a play's argument_specs: {options: ...} or the options themselves)
	if opts, ok := specs["options"].(map[string]interface{}); ok {
		return opts
	}
	return nil
}
