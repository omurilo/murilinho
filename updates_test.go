package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseSelection(t *testing.T) {
	list := []releaseInfo{{"v1.2.0", false, false}, {"v1.10.0-rc.10", false, true}, {"v1.10.0-rc.2", false, true}, {"v1.11.0", true, false}, {"v1.12.0", false, true}, {"v1.10.1-rc.1", false, false}, {"v3.0.1/evil", false, false}}
	for _, tc := range []struct {
		current string
		beta    bool
		want    string
	}{
		{"v1.1.0", false, "v1.2.0"}, {"v1.2.0", false, ""}, {"v1.12.0", true, ""}, {"dev", true, ""}, {"v1.2.0-rc.1", false, "v1.2.0"}, {"v1.1.0", true, "v1.12.0"},
	} {
		if got := nextRelease(list, tc.current, tc.beta); got != tc.want {
			t.Fatalf("selected %q", got)
		}
	}
	if nextRelease(list[:3], "v1.10.0-rc.9", true) != "v1.10.0-rc.10" {
		t.Fatal("RC ordering")
	}
}

func TestReleaseSignature(t *testing.T) {
	if _, err := signingKey(); err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(nil)
	tag := "v1.2.0"
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	f, _ := z.Create("murilinho")
	f.Write([]byte("good"))
	z.Close()
	data := buf.Bytes()
	sig := ed25519.Sign(priv, signedDigest(tag, data))
	if b, err := verifiedBinary(tag, data, sig, pub); err != nil || string(b) != "good" {
		t.Fatal(err)
	}
	if _, err := verifiedBinary("v1.2.1", data, sig, pub); err == nil {
		t.Fatal("wrong tag")
	}
	data[0] ^= 1
	if _, err := verifiedBinary(tag, data, sig, pub); err == nil {
		t.Fatal("tampered")
	}
	if _, err := boundedRead(strings.NewReader("123"), 2); err == nil {
		t.Fatal("oversized")
	}
}

func TestUpgradeSwapAndRecovery(t *testing.T) {
	for _, failure := range []error{nil, errors.New("bad start"), errStartUnknown} {
		root := t.TempDir()
		current := filepath.Join(root, "murilinho")
		if err := os.WriteFile(current, []byte("old"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "PERSONA.md"), []byte("mine"), 0600); err != nil {
			t.Fatal(err)
		}
		path, err := stageBinary(root, []byte("new"))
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
		if failure == nil || failure == errStartUnknown {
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
	db, err := openStore(root, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = initDB(db); err != nil {
		t.Fatal(err)
	}
	r := Runtime{Root: root, DB: db}
	if p, err := r.takeUpdate(100); err != nil || p.mode != "manual" || p.channel != "estável" || p.action != "check" {
		t.Fatal("bad defaults", err)
	}
	if p, err := r.takeUpdate(21699); err != nil || p.action != "" {
		t.Fatal("early poll", err)
	}
	if p, err := r.takeUpdate(21700); err != nil || p.action != "check" {
		t.Fatal("missing check", err)
	}
	if _, err = db.Exec("INSERT OR REPLACE INTO config VALUES('update_request','rollback')"); err != nil {
		t.Fatal(err)
	}
	p, err := r.takeUpdate(21701)
	if err != nil || p.action != "rollback" {
		t.Fatal(err)
	}
	if _, _, err = r.resolveUpdate(context.Background(), p); err == nil {
		t.Fatal("missing backup")
	}
	if p, err = r.takeUpdate(21702); err != nil || p.action != "" {
		t.Fatal("repeated rollback")
	}
	if err = transaction(db, func(tx *sql.Tx) error {
		for _, e := range []Event{
			{"kind": "request", "user": owner, "channel": "COTHER", "text": "atualizar"},
			{"kind": "request", "user": owner, "channel": botDM, "text": "rollback", "edited": true},
			{"kind": "request", "user": "other", "channel": botDM, "text": "atualização auto"},
		} {
			if _, err := command(tx, 1, e); err != nil {
				return err
			}
		}
		if getConf(tx, "update_mode", "") != "" || getConf(tx, "update_request", "") != "" {
			t.Fatal("unauthorized update")
		}
		if _, err := updateCommand(tx, root, "motor codex"); err == nil {
			t.Fatal("invalid panel command")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	lock, err := updateLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if l, err := updateLock(root); err == nil {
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
	path, err := stageBinary(root, []byte("#!/bin/sh\nexit 42\n"))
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
