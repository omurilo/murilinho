package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
)

func TestAutomationConfig(t *testing.T) {
	a, err := parseAutomation([]byte(`{"keep_awake":{"enabled":true},"schedules":[
 {"name":"renovar-acesso","command":["tool","login"],"check":["tool","status"],"every":"6h","run_at_start":true},
 {"name":"so-linux","command":["tool"],"every":"20m","timeout":"30s","os":["linux"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	first, second := a.Schedules[0], a.Schedules[1]
	if !a.KeepAwake.Enabled || first.every != 6*time.Hour || first.timeout != 10*time.Minute || !first.applies("windows") {
		t.Fatal(first)
	}
	if second.timeout != 30*time.Second || second.applies("darwin") || !second.applies("linux") {
		t.Fatal(second)
	}
	for _, bad := range []string{
		`{"unknown":1}`,
		`{"schedules":[{"name":"a","command":["x"],"every":"10s"}]}`,
		`{"schedules":[{"name":"a","command":[],"every":"1h"}]}`,
		`{"schedules":[{"name":"a","command":["x"],"check":[],"every":"1h"}]}`,
		`{"schedules":[{"name":"Com Espaço","command":["x"],"every":"1h"}]}`,
		`{"schedules":[{"name":"a","command":["x"],"every":"1h"},{"name":"a","command":["x"],"every":"1h"}]}`,
		`{"schedules":[{"name":"a","command":["x"],"every":"1h","os":["plan9"]}]}`,
		`{"schedules":[{"name":"a","command":["x"],"every":"1h","timeout":"48h"}]}`,
		`{"keep_awake":{"command":{"plan9":["x"]}}}`,
	} {
		if _, err := parseAutomation([]byte(bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestAutomationFile(t *testing.T) {
	root := t.TempDir()
	if a, err := loadAutomation(root); a != nil || err != nil {
		t.Fatal(a, err)
	}
	path := filepath.Join(root, automationFile)
	if err := os.WriteFile(path, []byte(`{"keep_awake":{"enabled":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if a, err := loadAutomation(root); err != nil || !a.KeepAwake.Enabled {
		t.Fatal(a, err)
	}
	if err := os.Chmod(path, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAutomation(root); err == nil {
		t.Fatal("arquivo gravável por terceiros aceito")
	}
}

func TestKeepAwakeCommand(t *testing.T) {
	for goos, want := range map[string][]string{
		"darwin":  {"caffeinate", "-w 42"},
		"linux":   {"systemd-inhibit", "--pid=42"},
		"windows": {"powershell", "-EncodedCommand"},
	} {
		argv, err := keepAwakeCommand(goos, 42, false, nil)
		if err != nil || argv[0] != want[0] || !strings.Contains(strings.Join(argv, " "), want[1]) {
			t.Fatal(goos, argv, err)
		}
	}
	if argv, _ := keepAwakeCommand("darwin", 42, true, nil); !strings.Contains(strings.Join(argv, " "), " -d ") {
		t.Fatal(argv)
	}
	if _, err := keepAwakeCommand("plan9", 42, false, nil); err == nil {
		t.Fatal("sistema desconhecido aceito")
	}
	argv, err := keepAwakeCommand("linux", 42, false, map[string][]string{"linux": {"custom", "--watch={pid}"}})
	if err != nil || len(argv) != 2 || argv[0] != "custom" || argv[1] != "--watch=42" {
		t.Fatal(argv, err)
	}
}

func TestAutomationCheck(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	ctx := context.Background()
	task := automationTask{Name: "a", Command: []string{"touch", mark}, Check: []string{"true"}, timeout: 10 * time.Second}
	if got := task.execute(ctx, dir); got != "" || base.Exists(mark) {
		t.Fatal("verificação válida não deveria executar o comando: " + got)
	}
	task.Check = []string{"false"}
	if got := task.execute(ctx, dir); !strings.HasPrefix(got, "concluído") || !base.Exists(mark) {
		t.Fatal(got)
	}
	task = automationTask{Name: "a", Command: []string{"false"}, timeout: 10 * time.Second}
	if got := task.execute(ctx, dir); got != "falhou: código de saída 1" {
		t.Fatal(got)
	}
	task = automationTask{Name: "a", Command: []string{"comando-inexistente-do-teste"}, timeout: 10 * time.Second}
	if got := task.execute(ctx, dir); got != "falhou: comando não encontrado" {
		t.Fatal(got)
	}
	task = automationTask{Name: "a", Command: []string{"sleep", "30"}, timeout: 100 * time.Millisecond}
	if got := task.execute(ctx, dir); !strings.HasPrefix(got, "tempo esgotado") {
		t.Fatal(got)
	}
}
