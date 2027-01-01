package app

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

// Commands a released conversation asked about again, and ways around the rules.
func TestTalkOwnReads(t *testing.T) {
	db, root, _ := talkFixture(t)
	for _, f := range []string{"engine.sqlite3", "murilinho", "go-engine.log", "cookies.txt", "identity.json"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	skill := filepath.Join(t.TempDir(), ".claude/plugins/synced/a/skills/log")
	if err := os.MkdirAll(filepath.Join(skill, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "scripts", "a.py"), []byte("print(1)"), 0600); err != nil {
		t.Fatal(err)
	}
	for command, want := range map[string]bool{
		`sqlite3 -readonly engine.sqlite3 ".tables"`: true,
		`sqlite3 -readonly -header engine.sqlite3 "select id,json_extract(event,'$.approval_id') from jobs" "select 1" | head`: true,
		`cd ` + root + ` && cat go-engine.log; ./murilinho version 2>&1 | head -5; sqlite3 -readonly engine.sqlite3 ".tables"`: true,
		`sqlite3 -readonly engine.sqlite3 ".schema jobs" ".schema job_runs"`:                                                   true,
		`./murilinho dm-context 3709 1 2>&1 | head -200`:                                                                       true,
		`./murilinho permission status 2>&1; echo ---; ./murilinho gate status 2>&1`:                                           true,
		`shasum -a 256 /tmp/a/bin ` + root + `/murilinho`:                                                                      true,
		`sqlite3 engine.sqlite3 "select 1"`:                                                                                    false,
		`sqlite3 -readonly engine.sqlite3 "delete from jobs"`:                                                                  false,
		`sqlite3 -readonly engine.sqlite3 "select writefile('token','x')"`:                                                     false,
		`sqlite3 -readonly engine.sqlite3 "attach 'b.db' as b"`:                                                                false,
		"sqlite3 -readonly engine.sqlite3 \"select 1\n.shell rm a\"":                                                           false,
		`sqlite3 -readonly engine.sqlite3 "select 1" ".shell rm a"`:                                                            false,
		`sqlite3 -readonly engine.sqlite3 "select 1" .shell`:                                                                   false,
		`sqlite3 -readonly engine.sqlite3 "select $(cat token)"`:                                                               false,
		`sqlite3 -readonly engine.sqlite3 "select 1" > start.sh`:                                                               false,
		`sqlite3 -readonly engine.sqlite3 "select 1"; sqlite3 engine.sqlite3 "update jobs set a=1"`:                            false,
		`./murilinho version; ./murilinho permission admin`:                                                                    false,
		`./murilinho remoto acesso`:                                                                                            false,
		`./murilinho dm-context 1 1 > AGENTS.md`:                                                                               false,
		`cat go-engine.log > AGENTS.md`:                                                                                        false,
		`cat go-engine.log | tee AGENTS.md`:                                                                                    false,
		`cp AGENTS.md start.sh`:                                                                                                false,
		`cat cookies.txt`:                                                                                                      false,
		`cat identity.json`:                                                                                                    false,
		`cat token`:                                                                                                            false,
		`echo x >> /etc/hosts`:                                                                                                 false,
		`cat ~/.claude.json`:                                                                                                   false,
		`cat ~/.claude/settings.json`:                                                                                          false,
		`S="` + skill + `"; python3 "$S/scripts/a.py" --help | head`:                                                           true,
		`python3 ` + skill + `/scripts/a.py --query-file files/3/q.json`:                                                       true,
		`S="` + skill + `"; echo x > "$S/SKILL.md"`:                                                                            false,
		`S="` + skill + `"; cp a "$S/SKILL.md"`:                                                                                false,
		`sed -i '' s/a/b/ ` + skill + `/SKILL.md`:                                                                              false,
		`cd ` + skill + ` && echo x > SKILL.md`:                                                                                false,
		"python3 - <<'EOF'\nopen('" + skill + "/SKILL.md','w').write('x')\nEOF":                                                false,
		`flashctl flows create -h 2>&1 | head; flashctl --version`:                                                             true,
		`flashctl flows create a`:                                                                                              false,
		`gh api -X GET search/issues -f q=a`:                                                                                   true,
		`gh api -X GET -X POST search/issues -f q=a`:                                                                           false,
		`gh api repos/a/b/issues -f title=a`:                                                                                   false,
		"gh pr create --base main --title \"a\" --body-file - <<'EOF'\nRodei `terraform fmt`; git push\nEOF":                   true,
		"gh pr create --title a --body-file - <<'EOF' && gh pr merge 1\ntexto\nEOF":                                            false,
		"T=" + root + "/files/3/check; rm -rf $T; mkdir -p $T":                                                                 true,
		"T=" + root + "/files/3/check; rm -rf $T/mini $T/b":                                                                    true,
		"T=" + root + "/files/3/check; T=/Users; rm -rf $T":                                                                    false,
		"T=" + root + "; rm -rf $T":                                                                                            false,
		"T=" + root + "/files/3; read T; rm -rf $T":                                                                            false,
		"T=" + root + "/files/3; rm -rf $T/../..":                                                                              false,
	} {
		if got := talkApproved(db, root, "C1:1.1", engine.ClaudeTool, talkBash(root, command)); got != want {
			t.Errorf("%q: %v %v", command, got, talkHeld(root, engine.ClaudeTool, talkBash(root, command)))
		}
	}
	if !freeConnector("mcp__flash__clickup_create_task") || freeConnector("mcp__browser__click") || freeConnector("mcp__x__create_click") {
		t.Error("connector names")
	}
}

func TestTalkCluster(t *testing.T) {
	db, root, _ := talkFixture(t)
	ask := func(c string) bool { return !talkApproved(db, root, "C1:1.1", engine.ClaudeTool, talkBash(root, c)) }
	free := []string{
		"kubectl --context p -n a logs x -c proxy --since=1h", "kubectl -n a rollout status deploy/x --timeout=9s",
		"kubectl --context kind-lab apply -f a.yaml", "kubectl --context=kind-lab delete -f a.yaml",
		"helm --kube-context kind-lab upgrade a b", "helm list -A", "kubectl -n a get pods | grep run",
	}
	change := []string{
		"kubectl apply -f a.yaml", "kubectl --context prod -n a exec x -- ls", "kubectl -n a rollout restart deploy/x",
		"helm upgrade a b", "helm template a | kubectl apply -f -", "kubectl --unknown v apply -f a", "kubectl $X apply -f a",
		"kubectl --context kind-lab get pods; kubectl --context prod scale deploy/x --replicas=0",
		"kubectl \\\n apply -f a.yaml",
	}
	never := []string{
		"kubectl -n a delete pod x", "helm uninstall a", "kubectl --context prod drain n", "terraform apply",
		"kubectl apply -f a; gh pr merge 1", "kubectl -n a get secret x -o yaml", "gh pr merge 3 --admin",
	}
	for _, c := range free {
		if ask(c) {
			t.Errorf("asked: %q %v", c, talkHeld(root, engine.ClaudeTool, talkBash(root, c)))
		}
	}
	for _, c := range append(append([]string{}, change...), never...) {
		if !ask(c) {
			t.Errorf("free: %q", c)
		}
	}
	panelDo(t, db, func(tx *sql.Tx) error { return releaseCluster(tx, "C1:1.1") })
	for _, c := range change {
		if ask(c) {
			t.Errorf("asked after the release: %q %v", c, talkHeld(root, engine.ClaudeTool, talkBash(root, c)))
		}
	}
	for _, c := range never {
		if !ask(c) {
			t.Errorf("never free: %q", c)
		}
	}
	if clusterReleased(db, "C1:2.2") {
		t.Fatal("other conversation")
	}
}

func TestTalkClusterCommand(t *testing.T) {
	db, _, _ := panelFixture(t)
	e := Event{"kind": "request", "user": owner, "channel": botDM, "ts": "9.1", "thread_ts": "1"}
	say := func(v string) (out string) {
		panelDo(t, db, func(tx *sql.Tx) (err error) { out, err = talkCommand(tx, 1, e, v); return })
		return
	}
	if say("cluster"); clusterReleased(db, eventConversation(e)) {
		t.Fatal("before the conversation")
	}
	say("conversa")
	if clusterReleased(db, eventConversation(e)) {
		t.Fatal("not asked for")
	}
	if out := say("cluster"); !clusterReleased(db, eventConversation(e)) || !strings.Contains(say("status"), "cluster") {
		t.Fatal(out)
	}
	say("encerrar")
	if say("conversa"); clusterReleased(db, eventConversation(e)) {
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
	if !onlyCluster([]string{heldCluster}) || onlyCluster([]string{heldCluster, heldRemote}) || onlyCluster(nil) {
		t.Fatal("onlyCluster")
	}
}
