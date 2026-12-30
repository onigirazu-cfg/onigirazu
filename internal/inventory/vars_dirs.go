package inventory

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/vault"

	"gopkg.in/yaml.v3"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// Variables from group_vars/ and host_vars/ next to an inventory source, as in
// Ansible: <dir>/group_vars/<group> is a file or a directory of such files
// merged in name order, otherwise <group>.yml, .yaml or .json is read. The same
// for host_vars/<host>. They override the variables written in the inventory.

// varsFileExts are the forms of a file name; the first one that exists is read
var varsFileExts = []string{"", ".yml", ".yaml", ".json"}

// loadVarsDirs reads group_vars and host_vars in dir into the loader state;
// later sources override earlier ones
func (msl *MultiSourceLoader) loadVarsDirs(dir string) error {
	for kind, target := range map[string]map[string]map[string]interface{}{
		"group_vars": msl.groupVarsFiles,
		"host_vars":  msl.hostVarsFiles,
	} {
		entries, err := os.ReadDir(filepath.Join(dir, kind))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		labels := msl.varsSources.Hosts
		known := func(name string) bool {
			for range hostEntries(msl.groupMap, name) { // a host may be written only in a group
				return true
			}
			return msl.hostMap[name] != nil
		}
		if kind == "group_vars" {
			labels = msl.varsSources.Groups
			known = func(name string) bool { return msl.groupMap[name] != nil }
		}
		found := make(map[string]map[string]string) // name -> form -> path
		for _, e := range entries {
			file := e.Name()
			if strings.HasPrefix(file, ".") || strings.HasSuffix(file, "~") {
				continue
			}
			path := filepath.Join(dir, kind, file)
			name, ext := file, filepath.Ext(file)
			// "db.example.com" is a name, "note.txt" is not one of ours
			if ext != "" && slices.Contains(varsFileExts, ext) && !isDir(path) {
				name = strings.TrimSuffix(file, ext)
			} else if ext = ""; filepath.Ext(file) != "" && !known(name) && !isDir(path) {
				continue
			}
			if found[name] == nil {
				found[name] = make(map[string]string)
			}
			found[name][ext] = path
		}
		for name, forms := range found {
			var files []string
			used := ""
			for _, ext := range varsFileExts {
				path, ok := forms[ext]
				switch {
				case !ok:
				case used != "":
					msl.logger.Warn("%s is not read, %s is there, as in Ansible", path, used)
				case isDir(path):
					used = path
					if files, err = varsFilesIn(path, nil); err != nil {
						return err
					}
				default:
					used, files = path, []string{path}
				}
			}
			if target[name] == nil {
				target[name] = make(map[string]interface{})
			}
			own := make(map[string]interface{})
			for _, path := range files {
				vars, err := readVarsFile(path)
				if err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
				if msl.trackSources {
					recordVarSources(labels, name, vars, path)
				}
				maps.Copy(target[name], vars)
				maps.Copy(own, vars)
				msl.logger.Debug("Loaded %d variables from %s", len(vars), path)
			}
			if kind == "group_vars" && len(own) > 0 {
				dirs := make([]map[string]interface{}, msl.varsDirsRead+1)
				copy(dirs, msl.groupVarsDirs[name])
				dirs[msl.varsDirsRead] = own
				msl.groupVarsDirs[name] = dirs
			}
		}
	}
	msl.varsDirsRead++
	return nil
}

// isDir follows links.
func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// varsFilesIn are the files of a directory such as group_vars/web and of the
// directories in it, in name order. above are the directories on the way here: a
// link back to one of them is not followed.
func varsFilesIn(dir string, above []string) ([]string, error) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if slices.Contains(above, real) {
		return nil, nil
	}
	above = append(slices.Clone(above), real)
	entries, err := os.ReadDir(dir) // sorted by name
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		name, ext := e.Name(), filepath.Ext(e.Name())
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") {
			continue
		}
		path := filepath.Join(dir, name)
		if !isDir(path) {
			if slices.Contains(varsFileExts, ext) {
				files = append(files, path)
			}
			continue
		}
		if ext != "" {
			continue
		}
		inner, err := varsFilesIn(path, above)
		if err != nil {
			return nil, err
		}
		files = append(files, inner...)
	}
	return files, nil
}

func readVarsFile(path string) (map[string]interface{}, error) {
	data, err := vault.ReadFile(path)
	if err != nil {
		return nil, err
	}
	vars := make(map[string]interface{})
	if filepath.Ext(path) == ".json" {
		err = json.Unmarshal(data, &vars)
	} else {
		err = yaml.Unmarshal(data, &vars)
	}
	return vars, err
}

// applyVarsFiles puts the collected group_vars and host_vars into the merged
// inventory: into group variables (creating groups such as "all" when only
// a file names them) and into every copy of a host
func (msl *MultiSourceLoader) applyVarsFiles() {
	for name, vars := range msl.groupVarsFiles {
		group := msl.groupMap[name]
		if group == nil {
			group = &types.Group{Name: name, Hosts: map[string]*types.Host{}}
			msl.groupMap[name] = group
		}
		if group.Vars == nil {
			group.Vars = make(map[string]interface{})
		}
		group.FileVars = msl.groupVarsDirs[name]
		for k, v := range vars {
			group.Vars[k] = v
			if msl.trackSources {
				recordSource(msl.sources.Groups, name, k, msl.varsSources.Groups[name][k])
			}
		}
	}
	setHostVars := func(name string, host *types.Host) {
		vars, ok := msl.hostVarsFiles[name]
		if !ok || host == nil {
			return
		}
		if host.Vars == nil {
			host.Vars = make(map[string]interface{})
		}
		for k, v := range vars {
			host.Vars[k] = v
			delete(host.ConnectionSecrets, k)
			if msl.trackSources {
				source := msl.varsSources.Hosts[name][k]
				recordSource(msl.sources.Hosts, name, k, source)
				msl.sources.hostLabels(host)[k] = source
			}
		}
	}
	// group entries are keyed by host name; their Name field may be empty
	seen := make(map[*types.Host]bool)
	for name, host := range msl.hostMap {
		setHostVars(name, host)
		seen[host] = true
	}
	for _, group := range msl.groupMap {
		for name, host := range group.Hosts {
			if !seen[host] {
				setHostVars(name, host)
				seen[host] = true
			}
		}
	}
}
