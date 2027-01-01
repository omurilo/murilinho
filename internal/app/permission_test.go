package app

import (
	"strings"
	"testing"

	"murilinho/internal/base"
)

func TestReadOnlyShell(t *testing.T) {
	const root = "/home/u/profile"
	for _, c := range []string{
		"ls -la", "pwd && git status --short | head -30", "git -C /src/app log --oneline -5", "grep -n foo main.go 2>/dev/null",
		"rg handler /src/app", "cd /src/app && rg handler", "cd ~/src/app 2>/dev/null && pwd", "ls\n\npwd\n", "kubectl --context exemplo -n app get pods", "gh pr view 13", "aws ec2 describe-instances --region us-east-1",
		"./murilinho remoto status", "./murilinho remote status", "./murilinho engine status", "./murilinho permission status", "find . -name '*.go'", "sort a.txt | uniq -c", "git branch -a", "echo 'a; b > c'",
		"cd /src/app 2>/dev/null\ngrep -n x main.go 2>/dev/null | head", "ls a 2>&1; ls b", "ls >/dev/null 2>&1 && pwd", "ls 2> /dev/null", "grep -n \"a\\\"b\\\\|c\\$d\" main.go", "echo 'x' 2>&1",
		"echo \"a\\\"; rm x; \\\"\"", "git fetch", "git fetch -q origin main 2>&1 | tail -1", "git -C /src/app fetch origin feat/x", "kubectl config get-contexts", "./murilinho monitor", "./murilinho automation",
	} {
		if !readOnlyShell(root, root, c) {
			t.Error("expected read-only:", c)
		}
	}
	for _, c := range []string{
		"", "ls & rm x", "ls\nrm x", "ls |\nrm x", "cd ~outro", "ls; rm x", "ls > x", "echo $HOME", "echo `id`", "echo \"$(id)\"", "(rm x)", "X=1 ls", "rm x", "env", "ps eww",
		"cat bot_token", "cat t*", "cat 'bot'_token", "grep -r . .", "rg xox", "rg x ..", "grep -nr x ~", "cat ~/.kube/config", "cat .env.local", "head engine.sqlite3",
		"find . -delete", "find . -fprintf x y", "find . -exec rm {} +", "sort -o x y", "sort --output=x y", "uniq a b", "rg --pre sh x /src", "date 1010", "jq -n env",
		"git push", "git branch -D x", "git branch novo", "git remote add x y", "git tag v1", "git diff --output=x", "git grep -Osh x", "git -c alias.x=!sh x", "git log --ext-diff",
		"kubectl get secret x -o yaml", "kubectl get pods,secrets", "kubectl get all", "kubectl delete pod x", "kubectl exec x -- ls", "kubectl -n get delete pod x", "kubectl get --raw /x",
		"gh api -X POST x", "gh pr merge 1", "aws ssm describe-parameters", "aws ecr get-login-password", "aws ec2 terminate-instances",
		"./murilinho permissao admin", "./murilinho permission admin", "./murilinho engine claude", "./murilinho upgrade", "./murilinho stop", "cd /tmp && ./murilinho status", "ls 2>x", "ls >/dev/nullx", "ls > /dev/null.txt", "ls >&3", "ls >>/dev/null", "ls >&2x", "ls \"2\">/dev/null", "ls 3>/dev/null", "ls a>/dev/null", "ls 2>/dev/null&", "ls 2>&1&& rm x", "echo \"\\\"$(id)\"", "echo \"\\\\\"; rm x", "echo \"\\\\$(id)\"", "ls 2>/dev/null $HOME",
		"git fetch --upload-pack=x origin", "git fetch /tmp/repo", "git fetch https://x/y", "git fetch origin main:main", "git fetch origin +a", "git fetch --prune", "git fetch --all", "kubectl config view", "kubectl config use-context x", "./murilinho automation x", "./murilinho approval-ttl 480",
		"terraform output", "go test ./...", "python3 -c x", "/tmp/ls", "cat a\\ b",
	} {
		if readOnlyShell(root, root, c) {
			t.Error("must ask:", c)
		}
	}
}

func TestPermissionPolicy(t *testing.T) {
	const root = "/home/u/profile"
	tool := func(name string, in Event) Event { return Event{"tool_name": name, "input": in} }
	for _, c := range []struct {
		p    Event
		risk bool
	}{
		{tool("Read", Event{"file_path": "/src/main.go"}), true},
		{tool("Read", Event{"file_path": root + "/bot_token"}), false},
		{tool("Grep", Event{"pattern": "x", "output_mode": "content"}), false},
		{tool("Grep", Event{"pattern": "x", "path": "/src/app", "output_mode": "content"}), true},
		{tool("Write", Event{"file_path": "/x"}), false},
		{tool("Bash", Event{"command": "ls"}), true},
		{tool("Bash", Event{"command": "ls", "dangerouslyDisableSandbox": true}), false},
		{tool("mcp__slack__slack_read_thread", Event{}), true},
		{tool("mcp__slack__slack_send_message", Event{}), false},
		{tool("mcp__data__certify_query", Event{}), false},
		{tool("mcp__x__get_or_create_user", Event{}), false},
		{tool("Novo", Event{}), false},
	} {
		if autoApproved(modeRisk, root, claudeTool, c.p) != c.risk || autoApproved("lixo", root, claudeTool, c.p) != c.risk {
			t.Error("risk", c.p)
		}
		if autoApproved(modeAsk, root, claudeTool, c.p) || !autoApproved(modeAdmin, root, claudeTool, c.p) {
			t.Error("mode", c.p)
		}
	}
}

func TestPermissionProvider(t *testing.T) {
	run := func(readonly bool, name string, input Event, auto, human bool) (*mockProvider, int, error) {
		p := fakeProvider(t, "claude")
		calls := 0
		p.request.ReadOnly = readonly
		p.request.Auto = func(string, Event) bool { return auto }
		p.request.Approve = func(string, Event) bool { calls++; return human }
		p.incoming <- Event{"type": "control_request", "request_id": "r", "request": Event{"subtype": claudeTool, "tool_use_id": "t", "tool_name": name, "input": input}}
		p.incoming <- Event{"type": "result", "session_id": "s", "subtype": "success", "result": "fim", "permission_denials": []any{}}
		err := p.execute()
		return p, calls, err
	}
	behavior := func(p *mockProvider) string {
		return base.Map(base.Map(p.sent[1]["response"])["response"]).Str("behavior")
	}
	if p, calls, err := run(false, "mcp__x__send", Event{}, true, false); err != nil || calls != 0 || behavior(p) != "allow" {
		t.Fatal("auto", err)
	}
	if p, calls, err := run(true, "Bash", Event{"command": "ls"}, true, true); err == nil || calls != 0 || behavior(p) != "deny" {
		t.Fatal("read-only run escaped its limits")
	}
	if p, calls, err := run(false, "mcp__x__send", Event{"text": "oi"}, false, true); err != nil || calls != 1 || behavior(p) != "allow" {
		t.Fatal("any tool must reach the owner", err)
	}
	if _, calls, err := run(false, "Write", Event{"file_path": "/x", "content": strings.Repeat("linha\n", 9000)}, false, false); err == nil || calls != 1 {
		t.Fatal("human denial must stop")
	}
	if p, calls, err := run(false, "Bash", Event{"command": strings.Repeat("echo a;", 9000)}, false, true); err != nil || calls != 0 || behavior(p) != "deny" || p.answer != "fim" {
		t.Fatal("undisplayable action must be refused without ending the turn", err)
	}
	args := strings.Join(providerArgs(ProviderRequest{Motor: "claude", Approve: func(string, Event) bool { return false }}), " ")
	if !strings.Contains(args, "--permission-prompt-tool stdio") || !strings.Contains(args, `"ask":["Bash"`) || strings.Contains(args, "bypass") {
		t.Fatal(args)
	}
}

func TestProposalMasking(t *testing.T) {
	path := "/srv/alguem/projects/exemplo/projeto/github-release/projeto/automation.go"
	label, raw := nativeDetails(claudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": "cat " + path}})
	if label != "Claude · Bash" || !strings.Contains(raw, path) {
		t.Fatal(label, raw)
	}
	secret := strings.Repeat("aB3", 8)
	for _, cmd := range []string{"curl -H 'Authorization: Bearer " + secret + "' x", "export TOKEN=" + secret, "x --api-key " + secret, "echo " + secret, "PASSWORD = curta9"} { // ggignore
		label, raw = nativeDetails(claudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": cmd}})
		if strings.Contains(raw, secret) || strings.Contains(raw, "curta9") || !strings.Contains(label, "ocultos") {
			t.Error(label, raw)
		}
	}
	if label, _ = nativeDetails(claudeTool, Event{"tool_name": "Read", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"file_path": "/x/.env"}}); !strings.Contains(label, "credenciais") {
		t.Fatal(label)
	}
}

func TestPermissionCommand(t *testing.T) {
	db, _, _ := panelFixture(t)
	send := func(e Event) string {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		out, err := command(tx, 1, e)
		if err != nil || tx.Commit() != nil {
			t.Fatal(err)
		}
		return out
	}
	ask := func(text string) Event {
		return Event{"kind": "request", "user": owner, "channel": botDM, "text": text}
	}
	if permissionMode(db) != modeRisk {
		t.Fatal("default")
	}
	for text, want := range map[string]string{"permissão god mode": modeAdmin, "permissao perguntar": modeAsk, "permissão perigoso": modeRisk} {
		if send(ask(text)); permissionMode(db) != want {
			t.Fatal(text)
		}
	}
	send(ask("permissão perigoso"))
	bad := ask("permissão admin")
	bad["channel"] = "COUTRO"
	send(bad)
	bad = ask("permissão admin")
	bad["user"] = "UOUTRO"
	send(bad)
	if permissionMode(db) != modeRisk {
		t.Fatal("changed outside the owner's DM")
	}
}

func TestComputerDenialSource(t *testing.T) {
	for _, c := range []struct {
		tool   string
		failed bool
		stop   bool
	}{{"Bash", false, false}, {"Bash", true, false}, {"Read", false, false}, {"mcp__slack__slack_read_thread", false, false}, {"mcp__computer-use__screenshot", false, true}, {"mcp__desktop__click", true, true}} {
		p := fakeProvider(t, "claude")
		p.incoming <- Event{"type": "assistant", "message": Event{"content": []any{Event{"type": "tool_use", "id": "t", "name": c.tool, "input": Event{}}}}}
		p.incoming <- Event{"type": "user", "message": Event{"content": []any{Event{"type": "tool_result", "tool_use_id": "t", "is_error": c.failed, "content": "Computer Use was not approved"}}}}
		p.incoming <- Event{"type": "result", "session_id": "s", "subtype": "success", "result": "fim"}
		if err := p.execute(); (err != nil) != c.stop {
			t.Error(c, err)
		}
	}
}
