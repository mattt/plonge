package mise

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadProjectsSkipsHomeConfigLinkedElsewhere leaves out a config in the
// home directory, reached through a symlink to the home, when the config file
// itself is a symlink to a dotfiles checkout.
func TestReadProjectsSkipsHomeConfigLinkedElsewhere(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(tmp, "home")
	alias := filepath.Join(tmp, "alias")
	versions := touch(t, filepath.Join(tmp, "dotfiles", "versions"))
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(versions, filepath.Join(home, ".tool-versions")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	env := Env{Home: home, MiseStateDir: filepath.Join(tmp, "state"), MiseSystemConfDir: filepath.Join(tmp, "etc")}
	dir := env.TrackedConfigsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(alias, ".tool-versions"), filepath.Join(dir, "home")); err != nil {
		t.Fatal(err)
	}
	got, err := ReadProjects(env)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Roots) != 0 {
		t.Errorf("roots = %q, want none", got.Roots)
	}
}
