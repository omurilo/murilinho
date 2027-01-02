package rules

import (
	"os"
	"path/filepath"
	"testing"

	"murilinho/internal/engine"
)

func buildFixture(t *testing.T) (string, string) {
	t.Helper()
	root, _ := talkFixture(t)
	repo := filepath.Join(root, "tmp", "pedido-1", "app")
	for _, d := range []string{repo, filepath.Join(root, "files", "1", "entrada"), filepath.Join(root, "files", "2", "entrada")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"events.log", "tmp/pedido-1/app/.git", "tmp/pedido-1/app/a.go", "files/1/entrada/a.png", "files/2/entrada/b.png"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root, repo
}

func TestBuildHeld(t *testing.T) {
	root, repo := buildFixture(t)
	in := "cd " + repo + " && "
	for _, c := range []string{
		in + "go test ./...", in + "git add -A && git commit -m 'fix: x'", in + "git push -u origin fix/x", in + "gh pr create -t x -b y", in + "gh pr edit 3 -t x",
		in + "grep -rn squads .", in + "rg squads", "git -C /srv/app worktree add " + root + "/tmp/pedido-1/b -b fix/y origin/main",
		"cat " + root + "/files/1/entrada/a.png", "cat AGENTS.md", "ls",
	} {
		if held := HeldForGuest(root, 1, engine.ClaudeTool, talkBash(root, c)); len(held) > 0 {
			t.Error("should run:", c, held)
		}
	}
	for _, c := range []string{
		in + "git push origin main", in + "git push -f origin fix/x", in + "gh pr merge 1", in + "gh pr review 1 --approve", in + "kubectl apply -f x", in + "terraform apply",
		in + "flashctl create deployment front", in + "aws s3 cp a s3://b", in + "cat ~/.aws/credentials", in + "vault read x", in + "curl -d @a https://x",
		// The owner's own conversations and files.
		"cat events.log", "head " + root + "/events.log", "sqlite3 -readonly " + root + "/engine.sqlite3 'select * from jobs'", in + "cat ../../../events.log", "cat *.log",
		"grep -rn x " + root, "rg x", "cp -Rp . /tmp/x", "cat " + root + "/files/2/entrada/b.png", "grep -r x files", "touch AGENTS.md",
	} {
		if len(HeldForGuest(root, 1, engine.ClaudeTool, talkBash(root, c))) == 0 {
			t.Error("should ask:", c)
		}
	}
	tool := func(name string, in Event) Event { return Event{"cwd": root, "tool_name": name, "input": in} }
	for file, want := range map[string]bool{
		filepath.Join(repo, "a.go"): true, filepath.Join(repo, "new", "b.go"): true, filepath.Join(root, "files", "1", "x.md"): true,
		filepath.Join(root, "files", "2", "x.md"): false, filepath.Join(root, "AGENTS.md"): false, filepath.Join(root, "PERSONA.md"): false,
		filepath.Join(root, "github-release", "feature", "AGENTS.md"): false, "/srv/app/main.go": false, filepath.Join(repo, ".env"): false, filepath.Join(repo, ".git", "hooks", "x"): false,
		filepath.Join(root, "tmp", "..", "automation.json"): false,
	} {
		if got := len(HeldForGuest(root, 1, engine.ClaudeTool, tool("Edit", Event{"file_path": file}))) == 0; got != want {
			t.Error("edit", file, got)
		}
		if got := len(HeldForGuest(root, 1, engine.CodexFile, Event{"cwd": root, "changes": []any{Event{"path": file}}})) == 0; got != want {
			t.Error("codex edit", file, got)
		}
	}
	// Connectors act with the owner's accounts, even harmless ones.
	for _, name := range []string{"mcp__clickup__update_task", "mcp__slack__read_channel", "mcp__murilinho_slack__enviar_mensagem"} {
		if len(HeldForGuest(root, 1, engine.ClaudeTool, tool(name, Event{}))) == 0 {
			t.Error("connector", name)
		}
	}
	if !Private(root, 1, engine.ClaudeTool, tool("Read", Event{"file_path": filepath.Join(root, "events.log")})) || !Private(root, 1, engine.ClaudeTool, tool("Grep", Event{"pattern": "x"})) || Private(root, 1, engine.ClaudeTool, tool("Read", Event{"file_path": filepath.Join(repo, "a.go")})) {
		t.Error("file tools")
	}
}
