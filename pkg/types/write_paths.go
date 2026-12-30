package types

import (
	"maps"
	"path"
	"strings"
)

// ParseBool accepts a YAML boolean and the strings templating produces
// ("{{ flag }}" renders to "true"): true/false, yes/no, on/off, 1/0
func ParseBool(val interface{}) (bool, bool) {
	switch v := val.(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "yes", "on", "1":
			return true, true
		case "false", "no", "off", "0":
			return false, true
		}
	}
	return false, false
}

// writePathArgs name the path a module writes, creates or deletes; the
// conditions are in WritePaths
var writePathArgs = map[string]string{
	"file": "path", "copy": "dest", "template": "dest", "lineinfile": "path",
	"blockinfile": "path", "replace": "path", "ini_file": "path", "get_url": "dest",
	"git": "dest", "subversion": "dest", "assemble": "dest", "unarchive": "dest",
	"archive": "dest", "tempfile": "path", "known_hosts": "path", "mount": "path",
	"sysctl": "sysctl_file", "yum_repository": "reposdir", "apt_key": "keyring",
	"systemd": "path", "config": "path", "pip": "virtualenv", "user": "home",
	"mysql_db": "target", "postgresql_db": "target",
}

// WritePaths returns the managed host paths a task may change.
func WritePaths(module string, args map[string]any) []string {
	module = ShortModuleName(module)
	key, ok := writePathArgs[module]
	if !ok {
		return nil
	}
	args = maps.Clone(args)
	CanonicalArgs(module, args)
	state, _ := args["state"].(string)
	paths := pathStrings(args[key])
	switch module {
	case "archive":
		value, set := args["remove"]
		remove, known := ParseBool(value)
		if set && (remove || !known) {
			source := args["path"]
			if s, ok := source.(string); ok {
				source = strings.Split(s, ",")
			}
			paths = append(paths, pathStrings(source)...)
		}
	case "mysql_db", "postgresql_db":
		if state != "dump" {
			return nil
		}
	case "user":
		create, set := ParseBool(args["create_home"])
		move, _ := ParseBool(args["move_home"])
		if set && !create && !move {
			return nil
		}
	case "systemd":
		content, _ := args["content"].(string)
		if content == "" && (state == "" || state == "present") {
			return nil
		}
	case "mount":
		// the mount point of swap
		if args["path"] == "none" {
			return nil
		}
	case "config":
		// a backup is written next to the file
		action, ok := args["action"].(string)
		if ok && action != "set" && action != "delete" && action != "merge" && action != "restore" && action != "backup" {
			return nil
		}
	case "yum_repository":
		file, _ := args["file"].(string)
		if file == "" {
			file, _ = args["name"].(string)
		}
		for _, dir := range paths {
			paths = append(paths, path.Join(dir, file+".repo"))
		}
	case "copy":
		// dest may be a directory: the file keeps its name in there
		if src, _ := args["src"].(string); src != "" && !strings.HasSuffix(src, "/") {
			for _, dest := range paths {
				paths = append(paths, path.Join(dest, path.Base(src)))
			}
		}
	}
	return paths
}

func pathStrings(value any) []string {
	var paths []string
	add := func(s string) {
		if s != "" {
			paths = append(paths, s)
		}
	}
	switch v := value.(type) {
	case string:
		add(v)
	case []string:
		for _, s := range v {
			add(s)
		}
	case []any:
		for _, item := range v {
			s, _ := item.(string)
			add(s)
		}
	}
	return paths
}
