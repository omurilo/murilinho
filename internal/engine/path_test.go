package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFindEngine(t *testing.T) {
	dir := t.TempDir()
	prev := folders
	defer func() { folders = prev }()
	folders = func() []string { return []string{filepath.Join(dir, "nada"), dir} }
	t.Setenv("PATH", "/usr/bin:/bin")
	var pe *Error
	if err := Find("motor-teste"); !errors.As(err, &pe) || Explain("transport:"+pe.Reason) == "" {
		t.Fatal(err)
	}
	if _, _, _, err := runCommand(context.Background(), Request{Root: dir, Motor: "codex", Prompt: "x"}, []string{"motor-teste"}); !errors.As(err, &pe) || pe.Reason != causeMissing {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "motor-teste"), []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := Find("motor-teste"); err != nil || os.Getenv("PATH") != "/usr/bin:/bin:"+dir {
		t.Fatal(err, os.Getenv("PATH"))
	}
}
