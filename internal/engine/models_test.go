package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelLists(t *testing.T) {
	dir := t.TempDir()
	bin := func(name, body string) []string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
		return []string{p}
	}
	claude := bin("claude", `read x; echo '{"type":"system"}'; echo '{"type":"control_response","response":{"subtype":"success","request_id":"models","response":{"models":[{"value":"default","displayName":"Default"},{"value":"opus","displayName":"Opus 9"},{"value":"a b; rm","displayName":"ruim"}]}}}'; cat >/dev/null`)
	if got, err := claudeModels(context.Background(), claude); err != nil || len(got) != 1 || got[0].ID != "opus" {
		t.Fatal(got, err)
	}
	codex := bin("codex", `read a; echo '{"id":1,"result":{}}'; read b; read c; echo '{"id":2,"result":{"data":[{"model":"gpt-9-sol","displayName":"Sol"},{"model":"gpt-x","hidden":true}],"nextCursor":"n"}}'; read d; echo '{"id":3,"result":{"data":[{"id":"gpt-9-luna"}],"nextCursor":null}}'; cat >/dev/null`)
	if got, err := codexModels(context.Background(), codex); err != nil || len(got) != 2 || got[1].ID != "gpt-9-luna" {
		t.Fatal(got, err)
	}
	if _, err := claudeModels(context.Background(), bin("mudo", "exit 1")); err == nil {
		t.Fatal("no answer must be an error")
	}
}

func TestModelArguments(t *testing.T) {
	for model, want := range map[string]string{"": "", "opus": "--model opus", "x; rm": ""} {
		args := strings.Join(arguments(Request{Motor: "claude", Model: model}), " ")
		if want == "" && strings.Contains(args, "--model") || !strings.Contains(args, want) {
			t.Error(model, args)
		}
	}
	t.Setenv("CLAUDE_CODE_SUBAGENT_MODEL", "")
	for _, c := range [][3]string{{"claude", "sonnet", "sonnet"}, {"claude", "", ""}, {"claude", "x; rm", ""}, {"codex", "sonnet", ""}} {
		got := ""
		for _, v := range environment(Request{Motor: c[0], Subagents: c[1]}) {
			if k, v, _ := strings.Cut(v, "="); k == "CLAUDE_CODE_SUBAGENT_MODEL" {
				got = v
			}
		}
		if got != c[2] {
			t.Error(c, got)
		}
	}
	args := strings.Join(arguments(Request{Motor: "claude", Agents: "{}", Approve: func(string, Event) bool { return false }}), " ")
	if !strings.Contains(args, "--agents {}") || strings.Contains(strings.Join(arguments(Request{Motor: "claude", Agents: "{}", ReadOnly: true}), " "), "--agents") {
		t.Fatal(args)
	}
}
