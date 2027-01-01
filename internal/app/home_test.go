package app

import (
	"os"
	"path/filepath"
	"testing"

	"murilinho/internal/base"
)

func TestFindProfile(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := func(name string, profile bool) string {
		p := filepath.Join(parent, name)
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
		if profile {
			if err := os.WriteFile(filepath.Join(p, "identity.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	empty, here, bin := dir("vazia", false), dir("aqui", true), dir("instalado", true)
	home, legacy, both := dir("h1", false), dir("h2", false), dir("h3", false)
	old := dir("h2/Library/Application Support/Murilinho", true)
	dir("h3/Library/Application Support/Murilinho", true)
	dir("h3/.murilinho", true)
	for _, c := range []struct{ name, cwd, exe, home, chosen, want string }{
		{"new install", empty, "/opt/bin/murilinho", home, "", filepath.Join(home, ".murilinho")},
		{"current folder", here, "/opt/bin/murilinho", both, "", here},
		{"next to the executable", empty, filepath.Join(bin, "murilinho"), both, "", bin},
		{"first installers", empty, "", legacy, "", old},
		{"default before the old folder", empty, "", both, "", filepath.Join(both, ".murilinho")},
		{"explicit choice", here, filepath.Join(bin, "murilinho"), both, empty, empty},
		{"relative choice", here, "", home, "perfil", ""},
		{"no home", empty, "", "", "", ""},
	} {
		got, err := findProfile(c.cwd, c.exe, c.home, c.chosen)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: %q %v", c.name, got, err)
		}
	}
}

func TestEnterProfile(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("HOME", parent)
	t.Setenv(homeVariable, "")
	want := filepath.Join(parent, ".murilinho")
	if _, err := enterProfile(false); err == nil || base.Exists(want) {
		t.Fatal("only setup creates the profile", err)
	}
	root, err := enterProfile(true)
	if err != nil || root != want {
		t.Fatal(root, err)
	}
	if info, err := os.Stat(want); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal(info, err)
	}
	if cwd, _ := os.Getwd(); cwd != want {
		t.Fatal(cwd)
	}
	t.Chdir(t.TempDir())
	if err = os.Chmod(want, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = enterProfile(true); err == nil {
		t.Fatal("setup accepted a folder open to other accounts")
	}
	t.Setenv(homeVariable, filepath.Join(parent, "outra"))
	if root, err = enterProfile(true); err != nil || root != filepath.Join(parent, "outra") {
		t.Fatal(root, err)
	}
}
