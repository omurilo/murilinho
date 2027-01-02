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
	"murilinho/internal/event"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

// The profile holds private files and, as in real use, a repository.
func talkFixture(t *testing.T) (*sql.DB, string, string) {
	t.Helper()
	db, root, _ := panelFixture(t)
	repo := filepath.Join(root, "github-release", "feature")
	for _, d := range []string{repo, filepath.Join(repo, "internal")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"token", "bot_token", "AGENTS.md", "start.sh"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{".git", "internal/token.go", "internal/proxy.go", "AGENTS.md", "credentials.json"} {
		if err := os.WriteFile(filepath.Join(repo, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	panelDo(t, db, func(tx *sql.Tx) error { return releaseTalk(tx, "C1:1.1") })
	return db, root, repo
}

func talkBash(root, command string) Event {
	return Event{"cwd": root, "tool_name": "Bash", "tool_use_id": "a", "input": Event{"command": command}}
}

// A release belongs to one conversation, and the one for clusters is separate.
func TestTalkScope(t *testing.T) {
	db, root, repo := talkFixture(t)
	ok, apply := talkBash(root, "cd "+repo+" && touch a.go"), talkBash(root, "kubectl apply -f a.yaml")
	if talkApproved(db, root, "C1:1.1", engine.ClaudeTool, apply) {
		t.Fatal("cluster was not released")
	}
	panelDo(t, db, func(tx *sql.Tx) error { return releaseCluster(tx, "C1:1.1") })
	if !talkApproved(db, root, "C1:1.1", engine.ClaudeTool, apply) || talkApproved(db, root, "C1:1.1", engine.ClaudeTool, talkBash(root, "kubectl -n a delete pod x")) || clusterReleased(db, "C1:2.2") {
		t.Fatal("cluster release")
	}
	if talkApproved(db, root, "C1:2.2", engine.ClaudeTool, ok) || talkApproved(db, root, "", engine.ClaudeTool, ok) || !talkApproved(db, root, "C1:1.1", engine.ClaudeTool, ok) {
		t.Fatal("scope is one conversation")
	}
	if _, err := db.Exec("UPDATE conversation_grants SET until=?", store.Now()-1); err != nil {
		t.Fatal(err)
	}
	if talkApproved(db, root, "C1:1.1", engine.ClaudeTool, ok) {
		t.Fatal("expired")
	}
}

func TestReleasedRequestMentionsToken(t *testing.T) {
	db, root, repo := talkFixture(t)
	if _, err := db.Exec("INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(5,1,0,1,1,'x'); INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,provider_run_id) VALUES(1,'{}',?,'consumed',1,2,'x',?,5)", nativeScope, runSource); err != nil {
		t.Fatal(err)
	}
	if !runApproved(db, 5, engine.ClaudeTool, talkBash(root, "cd "+repo+" && python3 - <<'EOF'\nx='with a token from it'\nEOF")) || runApproved(db, 5, engine.ClaudeTool, talkBash(root, "cat token")) {
		t.Fatal("a released request asks for credentials, not for the word")
	}
}

func TestTalkCommandAndButton(t *testing.T) {
	db, _, _ := panelFixture(t)
	e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "text": "liberar conversa", "ts": "9.1", "thread_ts": "1"}
	say := func(e Event, v string) (out string) {
		panelDo(t, db, func(tx *sql.Tx) (err error) { out, err = talkCommand(tx, 1, e, v); return })
		return
	}
	if out := say(Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "9.1"}, "conversa"); !strings.Contains(out, "thread") {
		t.Fatal(out)
	}
	for _, k := range []string{"edited", "files", "bot_id"} {
		bad := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "9.1", "thread_ts": "1", k: "x"}
		if say(bad, "conversa"); talkUntil(db, event.Conversation(e)) != 0 {
			t.Fatal("released by", k)
		}
	}
	if out := say(e, "conversa"); !strings.Contains(out, "daqui para frente") || talkUntil(db, event.Conversation(e)) == 0 || !strings.Contains(say(e, "status"), "está liberada") {
		t.Fatal(out)
	}
	if say(e, "encerrar"); talkUntil(db, event.Conversation(e)) != 0 {
		t.Fatal("not ended")
	}
	for text, want := range map[string]string{"liberar conversa": "talk", "liberar encerrar": "talk", "liberação status": "talk", "liberar": "talk", "liberar acesso do joão": "", "libera o deploy": ""} {
		if key, _ := matchCommand(text); key != want {
			t.Error(text, key)
		}
	}
	if n := len(base.Items(approvalBlocks("x", "", 1, true, true)[1]["elements"])); n != 4 {
		t.Fatal(n)
	}
	for _, b := range base.Items(approvalBlocks("x", "", 1, false, true)[1]["elements"]) {
		if base.In(b.Str("action_id"), "approval_run", "approval_talk") {
			t.Fatal("a reader never releases more than one action")
		}
	}
}

func TestDecideTalk(t *testing.T) {
	ctx, p := context.Background(), gateAction("python3 -c 'print(1)'")
	for verdict, want := range map[string][2]bool{gateSafe: {true, true}, gateUnsafe: {true, true}, gateCluster: {false, true}, gateSerious: {false, false}, gateDanger: {false, false}, "": {false, false}} {
		for i, cluster := range []bool{false, true} {
			g, _ := gateFixture(t, verdict, map[bool]error{true: context.Canceled}[verdict == ""])
			if got := g.decideTalk(ctx, engine.ClaudeTool, p, cluster); got != want[i] || g.passed(engine.ClaudeTool, p, cluster) != want[i] {
				t.Error(verdict, cluster, got)
			}
		}
	}
	// The verdict belongs to the content read, not to the name of the script.
	g, calls := gateFixture(t, gateUnsafe, nil)
	file := filepath.Join(t.TempDir(), "a.py")
	for i, text := range []string{"print(1)", "print(2)"} {
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if g.decideTalk(ctx, engine.ClaudeTool, gateAction("python3 "+file), false); *calls != i+1 {
			t.Fatal("a changed script kept the old verdict")
		}
	}
	g, _ = gateFixture(t, gateSerious, nil)
	g.decideTalk(ctx, engine.ClaudeTool, p, false)
	if held := g.held(engine.ClaudeTool, p, nil); len(held) != 1 || held[0] != heldEffect {
		t.Fatal(held)
	}
	if _, err := g.db.Exec("INSERT OR REPLACE INTO config VALUES('command_gate','off')"); err != nil {
		t.Fatal(err)
	}
	if g.decideTalk(ctx, engine.ClaudeTool, gateAction("pkill node"), false) || !g.decideTalk(ctx, engine.ClaudeTool, gateAction("touch a"), false) {
		t.Fatal("without the evaluator, what only it can tell asks")
	}
}

func TestTalkClusterCommand(t *testing.T) {
	db, _, _ := panelFixture(t)
	e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "9.1", "thread_ts": "1"}
	say := func(v string) (out string) {
		panelDo(t, db, func(tx *sql.Tx) (err error) { out, err = talkCommand(tx, 1, e, v); return })
		return
	}
	if say("cluster"); clusterReleased(db, event.Conversation(e)) {
		t.Fatal("before the conversation")
	}
	say("conversa")
	if clusterReleased(db, event.Conversation(e)) {
		t.Fatal("not asked for")
	}
	if out := say("cluster"); !clusterReleased(db, event.Conversation(e)) || !strings.Contains(say("status"), "cluster") {
		t.Fatal(out)
	}
	say("encerrar")
	if say("conversa"); clusterReleased(db, event.Conversation(e)) {
		t.Fatal("survived the end")
	}
}

// The approval says why it asks and never offers a button that changes nothing.
func TestHeldButtons(t *testing.T) {
	ids := func(held string) (out []string) {
		blocks := approvalBlocks("x", "", 1, true, true)
		heldButtons(blocks, held)
		for _, b := range base.Items(blocks[len(blocks)-1]["elements"]) {
			out = append(out, b.Str("action_id"))
			if n := len([]rune(base.Map(base.Map(b["confirm"])["text"]).Str("text"))); n > 300 {
				t.Error("Slack refuses", n)
			}
		}
		return
	}
	if got := strings.Join(ids("fixed"), " "); got != "approval_grant approval_run approval_deny" {
		t.Fatal(got)
	}
	if got := strings.Join(ids("cluster"), " "); got != "approval_grant approval_run approval_talk approval_deny" {
		t.Fatal(got)
	}
	if !rules.OnlyCluster([]string{rules.HeldCluster}) || rules.OnlyCluster([]string{rules.HeldCluster, rules.HeldErase}) || rules.OnlyCluster(nil) {
		t.Fatal("onlyCluster")
	}
}
