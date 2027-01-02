package upgrade

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"murilinho/internal/store"
)

func TestUpgradeSwapAndRecovery(t *testing.T) {
	for _, failure := range []error{nil, errors.New("bad start"), ErrStartUnknown} {
		root := t.TempDir()
		current := filepath.Join(root, "murilinho")
		if err := os.WriteFile(current, []byte("old"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "PERSONA.md"), []byte("mine"), 0600); err != nil {
			t.Fatal(err)
		}
		path, err := Stage(root, []byte("new"))
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		check := func(path, want string) {
			b, err := os.ReadFile(path)
			if err != nil || string(b) != want {
				t.Fatalf("expected %s, error %v", want, err)
			}
		}
		err = replaceAndStart(root, path, func() error {
			calls++
			if calls == 1 {
				check(current, "new")
				return failure
			}
			check(current, "old")
			return nil
		})
		if (err == nil) != (failure == nil) {
			t.Fatal("incorrect result")
		}
		if failure == nil || failure == ErrStartUnknown {
			check(current, "new")
			check(current+".previous", "old")
			if calls != 1 {
				t.Fatal("unsafe retry")
			}
		} else if calls != 2 {
			t.Fatal("no rollback")
		}
		check(filepath.Join(root, "PERSONA.md"), "mine")
	}
}
func TestUpdateScheduling(t *testing.T) {
	root := t.TempDir()
	db, err := store.Open(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	r := Updater{Root: root, DB: db}
	if p, err := r.take(100); err != nil || p.mode != "manual" || p.channel != "estável" || p.action != "check" {
		t.Fatal("bad defaults", err)
	}
	if p, err := r.take(21699); err != nil || p.action != "" {
		t.Fatal("early poll", err)
	}
	if p, err := r.take(21700); err != nil || p.action != "check" {
		t.Fatal("missing check", err)
	}
	if _, err = db.Exec("INSERT OR REPLACE INTO config VALUES('update_request','rollback')"); err != nil {
		t.Fatal(err)
	}
	p, err := r.take(21701)
	if err != nil || p.action != "rollback" {
		t.Fatal(err)
	}
	if _, _, err = r.resolve(context.Background(), p); err == nil {
		t.Fatal("missing backup")
	}
	if p, err = r.take(21702); err != nil || p.action != "" {
		t.Fatal("repeated rollback")
	}
	lock, err := Lock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if l, err := Lock(root); err == nil {
		l.Close()
		t.Fatal("concurrent upgrade")
	}
}

func TestUpgradeProcessFailure(t *testing.T) {
	root := t.TempDir()
	current := filepath.Join(root, "murilinho")
	if err := os.WriteFile(current, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	path, err := Stage(root, []byte("#!/bin/sh\nexit 42\n"))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	err = replaceAndStart(root, path, func() error {
		calls++
		return exec.Command(current, "serve").Run()
	})
	if err == nil || calls != 2 || exec.Command(current, "serve").Run() != nil {
		t.Fatal("failed to recover previous executable")
	}
}
