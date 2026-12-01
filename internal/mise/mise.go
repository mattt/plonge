// Package mise reads the projects that mise has recorded on disk.
package mise

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Env holds the environment values that locate mise's files.
// Empty fields fall back to mise's defaults.
type Env struct {
	Home              string
	MiseStateDir      string
	XDGStateHome      string
	MiseConfigDir     string
	XDGConfigHome     string
	MiseGlobalConfig  string
	MiseSystemConfDir string
}

// EnvFromOS reads Env from the process environment.
func EnvFromOS() Env {
	home, _ := os.UserHomeDir()
	return Env{
		Home:              home,
		MiseStateDir:      os.Getenv("MISE_STATE_DIR"),
		XDGStateHome:      os.Getenv("XDG_STATE_HOME"),
		MiseConfigDir:     os.Getenv("MISE_CONFIG_DIR"),
		XDGConfigHome:     os.Getenv("XDG_CONFIG_HOME"),
		MiseGlobalConfig:  os.Getenv("MISE_GLOBAL_CONFIG_FILE"),
		MiseSystemConfDir: os.Getenv("MISE_SYSTEM_CONFIG_DIR"),
	}
}

// TrackedConfigsDir returns the directory where mise links each config file it loads.
func (e Env) TrackedConfigsDir() string {
	switch {
	case e.MiseStateDir != "":
		return filepath.Join(e.MiseStateDir, "tracked-configs")
	case e.XDGStateHome != "":
		return filepath.Join(e.XDGStateHome, "mise", "tracked-configs")
	default:
		return filepath.Join(e.Home, ".local", "state", "mise", "tracked-configs")
	}
}

func (e Env) configDir() string {
	switch {
	case e.MiseConfigDir != "":
		return e.MiseConfigDir
	case e.XDGConfigHome != "":
		return filepath.Join(e.XDGConfigHome, "mise")
	default:
		return filepath.Join(e.Home, ".config", "mise")
	}
}

// isGlobal reports whether a config file is one of mise's global or system configs.
// It compares the paths as given and with symlinks resolved, so that a config
// reached through a symlink to the home directory still counts as global.
func (e Env) isGlobal(file string) bool {
	files := physicalForms(file)
	if e.MiseGlobalConfig != "" && hasCommon(files, physicalForms(e.MiseGlobalConfig)) {
		return true
	}
	sys := e.MiseSystemConfDir
	if sys == "" {
		sys = "/etc/mise"
	}
	for _, dir := range []string{e.configDir(), sys} {
		for _, f := range files {
			for _, d := range physicalForms(dir) {
				if within(f, d) {
					return true
				}
			}
		}
	}
	// A config file whose project root is the home directory,
	// such as ~/.tool-versions or ~/.config/mise.toml, applies everywhere.
	// Compare the folder that the config is in, as mise found it,
	// with home by identity on disk: the config file itself can be
	// a symlink to a file elsewhere, as in a dotfiles checkout.
	if e.Home == "" {
		return false
	}
	homes := physicalForms(e.Home)
	for _, f := range files {
		if slices.Contains(homes, ProjectRoot(f)) {
			return true
		}
	}
	return sameFolder(ProjectRoot(filepath.Clean(file)), e.Home)
}

// sameFolder reports whether a and b are the same folder on disk.
func sameFolder(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

// physicalForms returns path, cleaned, and the path with symlinks resolved
// when it differs.
func physicalForms(path string) []string {
	out := []string{filepath.Clean(path)}
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != out[0] {
		out = append(out, resolved)
	}
	return out
}

func hasCommon(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool { return slices.Contains(b, x) })
}

// Projects is the result of reading mise's tracked configs.
type Projects struct {
	Roots       []string // project roots, sorted, without duplicates
	BrokenLinks int      // links whose target is missing or is not a regular file
}

// ReadProjects reads the tracked-configs directory and maps each link to a project root.
// A missing directory gives no roots and no error.
func ReadProjects(e Env) (Projects, error) {
	dir := e.TrackedConfigsDir()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return Projects{}, nil
	}
	if err != nil {
		return Projects{}, err
	}
	var p Projects
	var roots []string
	for _, ent := range entries {
		link := filepath.Join(dir, ent.Name())
		target, err := os.Readlink(link)
		if err != nil {
			continue // not a symlink
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		target = filepath.Clean(target)
		info, err := os.Stat(target)
		if err != nil || !info.Mode().IsRegular() {
			p.BrokenLinks++
			continue
		}
		if e.isGlobal(target) {
			continue
		}
		roots = append(roots, ProjectRoot(target))
	}
	p.Roots = DropNested(roots, nil)
	return p, nil
}

// ProjectRoot maps a mise config file to the root of its project.
// Files in .config, .config/mise, .config/mise/conf.d, mise, or .mise
// belong to the directory above those directories.
func ProjectRoot(file string) string {
	dir := filepath.Dir(file)
	base := filepath.Base(file)
	if filepath.Base(dir) == "conf.d" && filepath.Base(filepath.Dir(dir)) == "mise" {
		dir = filepath.Dir(dir)
		base = "config.toml"
	}
	switch filepath.Base(dir) {
	case "mise", ".mise":
		// mise/config.toml, .mise/config.toml, and .config/mise/config.toml.
		// A project named "mise" with mise.toml at its top stays as it is.
		if strings.HasPrefix(base, "config") {
			dir = filepath.Dir(dir)
			if filepath.Base(dir) == ".config" {
				dir = filepath.Dir(dir)
			}
		}
	case ".config":
		// .config/mise.toml and .config/mise.local.toml.
		if strings.HasPrefix(base, "mise") {
			dir = filepath.Dir(dir)
		}
	}
	return dir
}

// DropNested sorts the roots and removes duplicates.
// It also removes each root inside another root for which covers is true,
// because a scan of that root includes it.
// A nil covers removes only duplicates.
func DropNested(roots []string, covers func(root string) bool) []string {
	clean := make([]string, 0, len(roots))
	for _, r := range roots {
		clean = append(clean, filepath.Clean(r))
	}
	sort.Strings(clean)
	var out []string
	for _, r := range clean {
		nested := false
		for _, o := range out {
			if r == o || covers != nil && within(r, o) && covers(o) {
				nested = true
				break
			}
		}
		if !nested {
			out = append(out, r)
		}
	}
	return out
}

// within reports whether path is dir or inside dir.
func within(path, dir string) bool {
	if path == dir {
		return true
	}
	if dir == string(filepath.Separator) {
		return strings.HasPrefix(path, dir)
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}
