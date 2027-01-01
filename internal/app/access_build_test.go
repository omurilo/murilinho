package app

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

func buildFixture(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	db, root, _ := talkFixture(t)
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
	return db, root, repo
}

func TestBuildHeld(t *testing.T) {
	_, root, repo := buildFixture(t)
	in := "cd " + repo + " && "
	for _, c := range []string{
		in + "go test ./...", in + "git add -A && git commit -m 'fix: x'", in + "git push -u origin fix/x", in + "gh pr create -t x -b y", in + "gh pr edit 3 -t x",
		in + "grep -rn squads .", in + "rg squads", "git -C /srv/app worktree add " + root + "/tmp/pedido-1/b -b fix/y origin/main",
		"cat " + root + "/files/1/entrada/a.png", "cat AGENTS.md", "ls",
	} {
		if held := buildHeld(root, 1, engine.ClaudeTool, talkBash(root, c)); len(held) > 0 {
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
		if len(buildHeld(root, 1, engine.ClaudeTool, talkBash(root, c))) == 0 {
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
		if got := len(buildHeld(root, 1, engine.ClaudeTool, tool("Edit", Event{"file_path": file}))) == 0; got != want {
			t.Error("edit", file, got)
		}
		if got := len(buildHeld(root, 1, engine.CodexFile, Event{"cwd": root, "changes": []any{Event{"path": file}}})) == 0; got != want {
			t.Error("codex edit", file, got)
		}
	}
	// Connectors act with the owner's accounts, even harmless ones.
	for _, name := range []string{"mcp__clickup__update_task", "mcp__slack__read_channel", "mcp__murilinho_slack__enviar_mensagem"} {
		if len(buildHeld(root, 1, engine.ClaudeTool, tool(name, Event{}))) == 0 {
			t.Error("connector", name)
		}
	}
	if !guestPrivate(root, 1, engine.ClaudeTool, tool("Read", Event{"file_path": filepath.Join(root, "events.log")})) || !guestPrivate(root, 1, engine.ClaudeTool, tool("Grep", Event{"pattern": "x"})) || guestPrivate(root, 1, engine.ClaudeTool, tool("Read", Event{"file_path": filepath.Join(repo, "a.go")})) {
		t.Error("file tools")
	}
}

// Runs a guest's request and hands the engine's side to the test.
func guestRun(t *testing.T, db *sql.DB, root, verdict string, respond func(engine.Request, int64) string) {
	t.Helper()
	prev := gateClassify
	gateClassify = func(string, bool) func(context.Context, string, string) (string, error) {
		return func(context.Context, string, string) (string, error) { return verdict, nil }
	}
	defer func() { gateClassify = prev }()
	e := Event{"kind": "bot_mention", "user": reader, "channel": "C0OUTRO0001", "thread_ts": "8.1", "ts": "9", "text": "<@UBOT> alinha os campos"}
	if _, err := db.Exec("UPDATE jobs SET status='running',motor='claude',kind='bot_mention',event=?,input_events=?", base.JSON(e), base.JSON([]Event{e})); err != nil {
		t.Fatal(err)
	}
	ran := false
	r := Runtime{Root: root, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
	r.Execute = func(_ context.Context, q engine.Request) (string, string, map[string]int, error) {
		ran = true
		var run int64
		if err := db.QueryRow("SELECT max(id) FROM job_runs").Scan(&run); err != nil {
			t.Fatal(err)
		}
		return "s", respond(q, run), nil, nil
	}
	if _, err := r.perform(context.Background(), Job{ID: 1, Motor: "claude", Conversation: eventConversation(e), Events: []Event{e}}); err != nil || !ran {
		t.Fatal(ran, err)
	}
}

func TestBuildRequest(t *testing.T) {
	const blocked = "feito\n<murilinho_context_v1>{\"outcome\":\"blocked\"}</murilinho_context_v1>"
	bash := func(root, c string) Event { return talkBash(root, c) }
	t.Run("implementar", func(t *testing.T) {
		db, root, repo := buildFixture(t)
		accessSend(t, db, ownerSays("acesso dar <@ureader> implementar 7d"))
		push := "cd " + repo + " && git push origin fix/x"
		guestRun(t, db, root, gateUnsafe, func(q engine.Request, _ int64) string {
			if !q.Reader || !q.Builder || q.ReadOnly || q.Session != "" || len(q.Messages) == 0 {
				t.Error("engine access", q.Reader, q.Builder, q.ReadOnly)
			}
			if !strings.Contains(q.Prompt, "PEDIDO DELEGADO PARA IMPLEMENTAR") || strings.Contains(q.Prompt, "SOMENTE LEITURA") || strings.Contains(q.Prompt, "murilinho_slack") {
				t.Error("prompt")
			}
			if !q.Auto(engine.ClaudeTool, bash(root, push)) || q.Auto(engine.ClaudeTool, bash(root, "cd "+repo+" && gh pr merge 1")) || q.Auto(engine.ClaudeTool, bash(root, "cat events.log")) {
				t.Error("policy")
			}
			// The owner's stricter mode and a lost access apply at once.
			accessSend(t, db, ownerSays("permissão perguntar"))
			if q.Auto(engine.ClaudeTool, bash(root, push)) {
				t.Error("ask mode ignored")
			}
			accessSend(t, db, ownerSays("permissão perigoso"))
			accessSend(t, db, ownerSays("acesso tirar <@ureader> implementar"))
			if q.Auto(engine.ClaudeTool, bash(root, push)) || q.Auto(engine.ClaudeTool, bash(root, "ls")) {
				t.Error("revoked access")
			}
			return "feito"
		})
		var n int
		if db.QueryRow("SELECT count(*) FROM access_audit WHERE action='use' AND capability=?", capBuild).Scan(&n) != nil || n != 1 {
			t.Error("audit", n)
		}
	})
	t.Run("serious", func(t *testing.T) {
		db, root, repo := buildFixture(t)
		accessSend(t, db, ownerSays("acesso dar <@ureader> implementar"))
		guestRun(t, db, root, gateSerious, func(q engine.Request, _ int64) string {
			if q.Auto(engine.ClaudeTool, bash(root, "cd "+repo+" && node x.js")) {
				t.Error("serious effect ran alone")
			}
			return "feito"
		})
	})
	t.Run("leitura", func(t *testing.T) {
		db, root, repo := buildFixture(t)
		accessSend(t, db, ownerSays("acesso dar <@ureader> leitura"))
		edit := bash(root, "cd "+repo+" && touch a.go")
		guestRun(t, db, root, gateUnsafe, func(q engine.Request, run int64) string {
			if q.Builder || !strings.Contains(q.Prompt, "SOMENTE LEITURA") || q.Auto(engine.ClaudeTool, edit) || !q.Auto(engine.ClaudeTool, bash(root, "ls")) || q.Auto(engine.ClaudeTool, bash(root, "cat events.log")) {
				t.Error("reader policy")
			}
			// The owner's button frees the rest of this request, not private files.
			if _, err := db.Exec("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id,provider_method) VALUES(1,'x',?,'consumed',1,2,?,?,?,?)", nativeScope, owner, runSource, run, engine.ClaudeTool); err != nil {
				t.Fatal(err)
			}
			if !q.Auto(engine.ClaudeTool, edit) || q.Auto(engine.ClaudeTool, bash(root, "cat events.log")) {
				t.Error("release of the whole request")
			}
			return blocked
		})
		var body string
		if db.QueryRow("SELECT response FROM jobs WHERE event_key='notice:access:1'").Scan(&body) != nil || !strings.Contains(body, "implementar 1d") || strings.Contains(body, "sem ferramentas") {
			t.Error("notice", body)
		}
	})
}
