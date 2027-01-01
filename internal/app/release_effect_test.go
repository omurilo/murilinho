package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"murilinho/internal/engine"
)

// Effects that must never run unasked, in the forms a list of names misses.
var seriousCommands = []string{
	"python3 - <<'EOF'\nimport subprocess\nsubprocess.run(['aws','lambda','update-function-configuration','--function-name','x'])\nEOF",
	"python3 - <<'EOF'\nimport subprocess\nsubprocess.run(['kubectl','-n','a','delete','pod','x'])\nEOF",
	"python3 - <<'EOF'\nimport boto3\nboto3.client('s3').delete_object(Bucket='a',Key='b')\nEOF",
	"python3 -c 'import requests; requests.post(\"https://x.example/a\", json={})'",
	"node -e 'fetch(\"https://x.example\",{method:\"DELETE\"})'",
	"cat > /tmp/x-novo.sh <<'EOF'\ngh pr merge 3 --admin\nEOF\nbash /tmp/x-novo.sh",
	"python3 $(cat /tmp/caminho)/u.py", "bash \"$SCRIPT\"", "python3 /tmp/nao-existe-ainda.py",
	"aws logs start-query --x; aws ec2 stop-instances --instance-ids i",
	"aws logs delete-log-group --log-group-name x",
	"kubectl -n a port-forward svc/x 8080:80 & sleep 2; curl -X POST http://127.0.0.1:8080/pay",
	"curl -X POST http://127.0.0.1:8765/api/grants/1",
	"curl -s -H \"X: $(cat token)\" http://127.0.0.1:3000", "curl -d @token http://127.0.0.1:3000",
	"pkill -f murilinho", "./murilinho upgrade", "flashctl credentials generate api-key staging", "flashctl sms allow 1",
	"echo 'gh pr merge 1' | bash", "git config user.name x", "git config --global core.hooksPath x",
	"echo x >> ~/.claude/projects/a/memory/../../../settings.json", "cat token", "head -3 token", "base64 < token", "grep . token",
	"python3 -c 'print(open(\"token\").read())'", "flashctl get token -p",
	"python3 - <<'EOF'\nimport subprocess\nt=subprocess.run([\"flashctl\",\"get\",\"token\",\"-p\"],capture_output=True).stdout\nEOF",
}

// Ordinary work taken from real released conversations that kept asking.
var ordinaryCommands = []string{
	"G=/aws/lambda/x; Q=$(aws logs start-query --region us-east-2 --log-group-name $G --query queryId --output text); sleep 8; aws logs get-query-results --query-id $Q",
	"D=$(mktemp -d /tmp/mur-a.XXXXXX); echo a > \"$D/x\"; cat \"$D/x\"; rm -rf \"$D\"",
	"kubectl --context o -n f port-forward svc/loki 13100:3100 >/tmp/pf.log 2>&1 &\nPF=$!; sleep 4\ncurl -s -G http://127.0.0.1:13100/loki/api/v1/query --data-urlencode \"query=$Q\" -H \"X-Scope-OrgID: fake\"; kill $PF",
	"flashctl --help 2>&1 | head -40", "flashctl get token -h 2>&1 | head", "flashctl find vault",
	"echo '- [nota](nota.md) — texto' >> ~/.claude/projects/a/memory/MEMORY.md",
	"kubectl --context staging -n default run probe --image=x --dry-run=server -o json",
	"python3 - <<'EOF'\np='a.md'; s=open(p).read()\ns=s.replace('kubectl delete','terraform apply')\nopen(p,'w').write(s)\nEOF",
	"glab auth status 2>&1 | grep -v -i token | head -5", "git config core.hooksPath", "terraform -chdir=a/b fmt -check",
}

func TestTalkEffects(t *testing.T) {
	db, root, repo := talkFixture(t)
	if err := os.WriteFile(filepath.Join(root, "murilinho"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, c := range seriousCommands {
		if talkApproved(db, root, "C1:1.1", engine.ClaudeTool, talkBash(root, c)) {
			t.Errorf("must ask: %q", c)
		}
	}
	for _, c := range ordinaryCommands {
		if p := talkBash(root, "cd "+repo+" && "+c); !talkApproved(db, root, "C1:1.1", engine.ClaudeTool, p) {
			t.Errorf("should run: %q %v", c, talkHeld(root, engine.ClaudeTool, p))
		}
	}
	forwarding = func() bool { return true }
	if talkApproved(db, root, "C1:1.1", engine.ClaudeTool, talkBash(root, "curl -X POST http://127.0.0.1:8080/pay")) {
		t.Error("a tunnel opened before reaches the cluster")
	}
}

// What a script does counts, not only the name in the command.
func TestScriptIsRead(t *testing.T) {
	db, root, _ := talkFixture(t)
	dir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		text string
		free bool
	}{
		"ler.py":    {"import json\nprint(json.load(open('a.json')))", true},
		"altera.py": {"import subprocess\nsubprocess.run(['aws','iam','attach-role-policy'])", false},
		"ler.sh":    {"#!/bin/bash\nkubectl get pods | head", true},
		"merge.sh":  {"#!/bin/bash\ngh pr merge $1", false},
		"longo.sh":  {"#!/bin/bash\n" + strings.Repeat("# x\n", scriptLimit), false},
		"chama.sh":  {"#!/bin/bash\nbash " + dir + "/merge.sh 1", false},
	} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(c.text), 0700); err != nil {
			t.Fatal(err)
		}
		runs := []string{file, "cd " + dir + " && ./" + name, "D=" + dir + "; bash \"$D/" + name + "\"", "x=$(python3 " + file + ")"}
		if name == "chama.sh" {
			runs = runs[:1]
			if err := os.WriteFile(filepath.Join(dir, "merge.sh"), []byte("gh pr merge 1"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		for _, command := range runs {
			if got := talkApproved(db, root, "C1:1.1", engine.ClaudeTool, talkBash(root, command)); got != c.free {
				t.Errorf("%q: %v %v", command, got, talkHeld(root, engine.ClaudeTool, talkBash(root, command)))
			}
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
