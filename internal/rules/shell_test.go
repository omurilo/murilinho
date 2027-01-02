package rules

import (
	"strings"
	"testing"

	"murilinho/internal/engine"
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
		if AutoApproved(engine.ModeRisk, root, engine.ClaudeTool, c.p) != c.risk || AutoApproved("lixo", root, engine.ClaudeTool, c.p) != c.risk {
			t.Error("risk", c.p)
		}
		if AutoApproved(engine.ModeAsk, root, engine.ClaudeTool, c.p) || !AutoApproved(engine.ModeAdmin, root, engine.ClaudeTool, c.p) {
			t.Error("mode", c.p)
		}
	}
}

func TestProposalMasking(t *testing.T) {
	path := "/srv/alguem/projects/exemplo/projeto/github-release/projeto/automation.go"
	label, raw := Describe(engine.ClaudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": "cat " + path}})
	if label != "Claude · Bash" || !strings.Contains(raw, path) {
		t.Fatal(label, raw)
	}
	secret := strings.Repeat("aB3", 8)
	for _, cmd := range []string{"curl -H 'Authorization: Bearer " + secret + "' x", "export TOKEN=" + secret, "x --api-key " + secret, "echo " + secret, "PASSWORD = curta9"} { // ggignore
		label, raw = Describe(engine.ClaudeTool, Event{"tool_name": "Bash", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"command": cmd}})
		if strings.Contains(raw, secret) || strings.Contains(raw, "curta9") || !strings.Contains(label, "ocultos") {
			t.Error(label, raw)
		}
	}
	if label, _ = Describe(engine.ClaudeTool, Event{"tool_name": "Read", "tool_use_id": "t", "cwd": "/tmp", "input": Event{"file_path": "/x/.env"}}); !strings.Contains(label, "credenciais") {
		t.Fatal(label)
	}
}

func TestShellBody(t *testing.T) {
	for in, want := range map[string]string{
		`/bin/zsh -lc 'ls -la'`: "ls -la", `/bin/zsh -lc 'echo '\''a'\'' $x'`: "echo 'a' $x", `/bin/bash -c "grep \"a\" b.go"`: `grep "a" b.go`, `/bin/zsh -lc ls`: "ls",
		"ls -la": "ls -la", `/bin/zsh -lc 'ls' extra`: `/bin/zsh -lc 'ls' extra`, `/bin/zsh -lc 'ls'; rm x`: `/bin/zsh -lc 'ls'; rm x`, `/bin/zsh -ic 'ls'`: `/bin/zsh -ic 'ls'`,
		`/bin/zsh -lc "$(rm x)"`: `/bin/zsh -lc "$(rm x)"`, `/tmp/zsh -lc 'ls'`: `/tmp/zsh -lc 'ls'`, `/bin/zsh -lc 'ls`: `/bin/zsh -lc 'ls`,
	} {
		if got := shellBody(in); got != want {
			t.Errorf("%s: %q", in, got)
		}
	}
	const root = "/home/u/profile"
	for command, want := range map[string]bool{`/bin/zsh -lc 'ls -la | head'`: true, `/bin/zsh -lc 'touch x'`: false, `/bin/zsh -lc 'cat .env'`: false} {
		if AutoApproved(engine.ModeRisk, root, engine.CodexCommand, Event{"command": command, "cwd": "/src"}) != want {
			t.Error(command)
		}
	}
}

func TestGateAlwaysAsks(t *testing.T) {
	for _, c := range []string{"git push", "cd x && git -C /a push origin", "git commit -m x", "x=$(git reset --hard)", "gh pr merge 1", "gh pr edit 1 -t x", "gh api /x -X POST", "gh api /x -f body=oi", "gh api graphql -f query='mutation{x}'",
		"for p in a; do rm $p; done", "ls | xargs rm -f", "sudo ls", "ssh host ls", "kubectl -n a rollout restart x", "kubectl delete pod $p", "gh api -X POST /x", "terraform apply", "cat $HOME/.aws/credentials", "head -c 8 bot_token", "cat .env", "curl -d x https://hooks.slack.com/x", "vault read x"} {
		if !AlwaysAsks(c) {
			t.Error("must ask:", c)
		}
	}
	for _, c := range []string{"for f in a b; do head $f; done", "git log | awk '{print $1}'", "git merge-base HEAD origin/main | cut -c1-7", "gh pr view 1 --json title | jq .title", "gh api repos/x/y/pulls/1/files --jq '.[].filename'", "kubectl get pods -o json | jq '.items[0]'", "awk '{print $2}' merge.go"} {
		if AlwaysAsks(c) {
			t.Error("left to the model:", c)
		}
	}
}

func TestCookieFilesAsk(t *testing.T) {
	for file, secret := range map[string]bool{"/p/cookies.txt": true, "/p/grafana_cookiejar.txt": true, "/p/cookies.json": true, "/p/Cookies": true, "/p/cookie-grafana.txt": true, "/src/cookie.go": false, "/src/cookie-banner.tsx": false, "/src/docs/cookies.md": false} {
		if secretPath.MatchString(file) != secret {
			t.Error(file)
		}
		if readOnlyShell("/p", "/tmp", "cat "+file) == secret || readOnlyTool("/p", "Read", Event{"file_path": file}) == secret {
			t.Error("leitura", file)
		}
	}
}

// Using one of these files always asks, in every way of writing it.
func TestCredentialsAsk(t *testing.T) {
	root := "/perfil"
	for _, cmd := range []string{
		"cat /perfil/credentials/vault/token", "curl -b /perfil/credentials/grafana/cookies.txt https://grafana.exemplo.test/api",
		"python3 consulta.py --jar /perfil/credentials/grafana/sessao", `VAULT_TOKEN="$(cat '/perfil/credentials/vault/token')" vault kv get x`,
	} {
		p := Event{"tool_name": "Bash", "input": Event{"command": cmd}, "cwd": root}
		if readOnlyShell(root, root, cmd) || !AlwaysAsks(cmd) || len(Held(root, engine.ClaudeTool, p)) == 0 {
			t.Error("does not ask", cmd)
		}
	}
	if readOnlyTool(root, "Read", Event{"file_path": "/perfil/credentials/grafana/sessao"}) {
		t.Error("read without asking")
	}
}
