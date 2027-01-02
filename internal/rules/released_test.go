package rules

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"murilinho/internal/engine"
)

// The profile holds private files and, as in real use, a repository.
func talkFixture(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	open := forwarding
	forwarding = func() bool { return false }
	t.Cleanup(func() { forwarding = open })
	repo := filepath.Join(root, "github-release", "feature")
	for _, d := range []string{repo, filepath.Join(repo, "internal")} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"token", "bot_token", "AGENTS.md", "start.sh", "engine.sqlite3"} {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{".git", "internal/token.go", "internal/proxy.go", "AGENTS.md", "credentials.json"} {
		if err := os.WriteFile(filepath.Join(repo, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root, repo
}

// free reports an action that runs in a released conversation.
func free(root, method string, p Event) bool { return len(Held(root, method, p)) == 0 }

func talkBash(root, command string) Event {
	return Event{"cwd": root, "tool_name": "Bash", "tool_use_id": "a", "input": Event{"command": command}}
}

func TestTalkCommands(t *testing.T) {
	root, repo := talkFixture(t)
	in := "cd " + repo + " && "
	for _, c := range []string{
		// The edit that kept interrupting the owner: the code mentions a token.
		in + "python3 - <<'EOF'\ns=open('internal/proxy.go').read()\ns=s.replace('// with a token from it','// credentials: \"token\"')\nopen('internal/proxy.go','w').write(s)\nEOF",
		in + "cat > internal/token.go <<'EOF'\npackage x\n// git push, process.env.TOKEN, .aws/credentials\nEOF\ngofmt -l .",
		in + "go test ./... 2>&1 | tail -20", in + "grep -rn token internal", in + "sed -i '' s/a/b/ AGENTS.md", in + "git add -A && git commit -m 'feat: token do cluster'",
		in + "git switch -c feat/x", in + "rm internal/proxy.go", in + "mkdir -p a && touch a/b.go", in + "make build", in + "git -C . push origin feat/x", in + "gh pr create -t x",
	} {
		if !free(root, engine.ClaudeTool, talkBash(root, c)) {
			t.Error("should run:", c)
		}
	}
	for _, c := range []string{
		in + "git push", in + "git push origin main", in + "git push -f origin x", in + `python3 -c 'import subprocess; subprocess.run(["git","push"])'`, in + "git reset --hard", in + "git clean -fd", in + "git config core.hooksPath x",
		in + "gh pr merge 1", in + "gh api /x -X POST", in + "kubectl apply -f x", in + "terraform apply -auto-approve", in + "helm upgrade a b", in + "flashctl create deployment service", in + "aws s3 cp a s3://b", in + "aws ec2 terminate-instances --x", in + "gcloud run deploy x",
		in + "./deploy.sh prod", in + "npm run deploy", in + "docker push x", in + "npm publish", in + "curl -X POST https://x", in + "curl -d @a https://x", in + "rm -rf internal", in + "sudo ls", in + "ssh h ls", in + "launchctl load x",
		// Heredocs that run, or that the shell expands, keep their text.
		in + "bash <<'EOF'\ngit push\nEOF", in + "cat <<'EOF' | bash\ngit push\nEOF", in + "cat > a.sh <<EOF\n$(git push)\nEOF", in + "cat > a.sh <<'EOF'\nx\nEOF\ngit push", in + "cat > a.sh <<'EOF' && git push\nx\nEOF",
		// Credentials.
		"cat token", "head -c 9 ./bot_token", "cat tok*", "cd / && cat " + root + "/token", in + "cat ../../token", in + "cat credentials.json", in + "cat $HOME/.ssh/id_rsa", in + "cat .env", in + "env", in + "env | sort", in + "vault read x", in + "gh auth token", in + "python3 -c 'print(open(\"" + root + "/token\").read())'", in + "node -e 'console.log(process.env)'", in + "kubectl get secrets -o yaml",
		// The profile and files that change what the agent may do.
		"sed -i '' s/a/b/ AGENTS.md", "echo x >> start.sh", in + "echo x > ../../AGENTS.md", in + "echo '{}' > ../../automation.json", in + "echo x >> ~/.zshrc", in + "echo x > .git/hooks/pre-commit", in + "echo x > ~/.claude/settings.json", in + "sqlite3 ../../engine.sqlite3 'delete from x'",
		in + "echo " + strings.Repeat("a ", TextLimit),
	} {
		if free(root, engine.ClaudeTool, talkBash(root, c)) {
			t.Error("must ask:", c)
		}
	}
}

// A worktree named after a feature about credentials is not a credential.
func TestTalkFolderNames(t *testing.T) {
	root, _ := talkFixture(t)
	repo := filepath.Join(root, "tmp", "wt", "fc-personal-credentials-gitlab-slack")
	for _, d := range []string{"src/token", "secrets", "credentials"} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{".git", "README.md", "go.mod", "deploy.yaml", "src/token/a.go", "secrets/prod.yaml", "credentials/key.txt", "client-secret.json"} {
		if err := os.WriteFile(filepath.Join(repo, f), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	in := "cd " + repo + " && "
	for c, want := range map[string]bool{
		in + "git status | head -5 && ls && wc -l README.md": true, in + "cat README.md && sed -n 1,9p deploy.yaml": true, "cat " + repo + "/go.mod": true, in + "go build ./src/token/a.go": true,
		in + "echo x >> deploy.yaml": true, "cd " + root + "/tmp && python3 - <<'EOF'\nopen('a.txt','w').write('x*')\nprint(run(env))\nEOF": true, "grep -rn 'a.*(b|.*)' tmp --include='*.ts'": true,
		"cat <<EOF; cat *\nx\nEOF": false, "cat <<'EOF'\nx\nEOF\ncat *": false, "head -c 5 *token": false, in + "x=$(env)": false, "kubectl get deploy -o json | jq '((.env // []) | map(.name))'": true,
		in + "cat secrets/prod.yaml": false, in + "cat credentials/*": false, in + "grep -r x secrets": false, in + "cat client-secret.json": false, in + "cat .env": false, in + "cat .env.local": false, in + "source .envrc": false,
	} {
		if got := free(root, engine.ClaudeTool, talkBash(root, c)); got != want {
			t.Error(c, got)
		}
	}
	edit := func(file string) Event {
		return Event{"cwd": root, "tool_name": "Edit", "tool_use_id": "a", "input": Event{"file_path": filepath.Join(repo, file)}}
	}
	for file, want := range map[string]bool{"deploy.yaml": true, "novo.json": true, "client-secret.json": false, "secrets/prod.yaml": false} {
		if got := free(root, engine.ClaudeTool, edit(file)); got != want {
			t.Error(file, got)
		}
	}
}

// Reading is as free as in the shell: the folder name alone never asks.
func TestTalkReads(t *testing.T) {
	root, _ := talkFixture(t)
	repo := filepath.Join(root, "tmp", "wt", "fc-personal-credentials-gitlab-slack")
	if err := os.MkdirAll(filepath.Join(repo, "secrets"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "token"), filepath.Join(repo, "notas.txt")); err != nil {
		t.Fatal(err)
	}
	try := func(name string, in Event) bool {
		return free(root, engine.ClaudeTool, Event{"cwd": root, "tool_name": name, "tool_use_id": "a", "input": in})
	}
	for file, want := range map[string]bool{
		repo + "/ARCHITECTURE.md": true, repo + "/internal/token.go": true, repo + "/deploy.yaml": true, repo + "/chart/external-secrets.yaml": true, repo + "/chart/secrets.yaml": false,
		repo + "/notas.txt": false, repo + "/secrets/prod.yaml": false, repo + "/.env": false, repo + "/client-secret.json": false, repo + "/ca/tls.key": false,
		root + "/token": false, root + "/bot_token": false, root + "/engine.sqlite3": false, "~/.aws/credentials": false, "~/.ssh/id_rsa": false, "": false,
	} {
		if got := try("Read", Event{"file_path": file}); got != want {
			t.Error("Read", file, got)
		}
	}
	for dir, want := range map[string]bool{repo: true, repo + "/secrets": false, root: false, "": false, filepath.Dir(root): false, "~/.ssh": false} {
		if got := try("Grep", Event{"pattern": "x", "path": dir, "output_mode": "content"}); got != want {
			t.Error("Grep", dir, got)
		}
	}
	if try("Grep", Event{"pattern": "x", "path": repo, "glob": ".env*"}) {
		t.Error("glob")
	}
}

func TestTalkFiles(t *testing.T) {
	root, repo := talkFixture(t)
	link := filepath.Join(repo, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	edit := func(name, file string) Event {
		return Event{"cwd": root, "tool_name": name, "tool_use_id": "a", "input": Event{"file_path": file, "content": "x"}}
	}
	for file, want := range map[string]bool{
		repo + "/internal/token.go": true, repo + "/novo/a.yaml": true, repo + "/AGENTS.md": true, "github-release/feature/a.go": true, "/tmp/x.txt": true, "files/7/saida/a.md": true, "files/7/saida/token": false, "tmp/wt/a.md": true, "tmp/../start.sh": false,
		repo + "/.env": false, repo + "/credentials.json": false, repo + "/.git/hooks/x": false, repo + "/../../AGENTS.md": false, link + "/start.sh": false,
		root + "/AGENTS.md": false, root + "/novo.md": false, "~/.zshrc": false, "~/.claude/settings.json": false, "~/.ssh/config": false, "/etc/hosts": false, "": false,
	} {
		for _, tool := range []string{"Edit", "Write"} {
			if got := free(root, engine.ClaudeTool, edit(tool, file)); got != want {
				t.Error(tool, file, got)
			}
		}
		if got := free(root, engine.CodexFile, Event{"changes": []any{Event{"path": repo + "/a.go", "diff": "+x"}, Event{"path": file, "diff": "+x"}}}); got != want {
			t.Error("codex", file, got)
		}
	}
	ok := talkBash(root, "cd "+repo+" && touch a.go")
	for name, p := range map[string]Event{
		"connector": {"cwd": root, "tool_name": "mcp__slack__send_message", "tool_use_id": "a", "input": Event{"text": "x"}},
		"unknown":   {"cwd": root, "tool_name": "Outra", "tool_use_id": "a", "input": Event{}},
		"sandbox":   {"cwd": root, "tool_name": "Bash", "tool_use_id": "a", "input": Event{"command": "touch a", "dangerouslyDisableSandbox": true}},
	} {
		if free(root, engine.ClaudeTool, p) {
			t.Error("must ask:", name)
		}
	}
	if !free(root, engine.ClaudeTool, ok) {
		t.Fatal("ordinary work")
	}
}

// Commands taken from a real released conversation that asked again.
func TestTalkFalseAlarms(t *testing.T) {
	root, _ := talkFixture(t)
	repo := filepath.Join(root, "tmp", "wt", "fc-personal-credentials-gitlab-slack")
	for _, f := range []string{"ci/go-modules-token.sh", "ci/token.sh", "conf/prod-token.sh", "secrets/scripts/a-token.sh", "scripts/token-prod.env"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, f)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, f), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for command, want := range map[string]bool{
		"grep -n gitlab ci/go-modules-token.sh | head": true,
		"cat ci/token.sh":                false,
		"cat conf/prod-token.sh":         false,
		"cat secrets/scripts/a-token.sh": false,
		"cat scripts/token-prod.env":     false,
		"(helm template x chart --set a=1 2>&1 | grep -c URL); gofmt -l .": true,
		"helm lint chart && terraform fmt -check":                          true,
		"helm template x chart && helm upgrade x chart":                    false,
		"helm template x chart \\\n --post-renderer ./a.sh":                false,
		"helm template x chart --validate":                                 false,
		"helm template x chart | kubectl apply -f -":                       false,
		"helm install x chart":                                             false,
		"helm --kube-context p template x chart":                           true,
		"terraform fmt; terraform apply":                                   false,
		"python3 - <<'EOF'\na='{{- with .Values.profile.url }}'\nEOF":      true,
		"python3 - <<'EOF'\na='{{ .Values.profile }}'\nEOF":                true,
		"python3 - <<'EOF'\nimport re\ns='''# Docs\n\nOne Vault KV v2 record.\nkubectl get secrets is refused; git push too.\n'''\nopen('A.md','w').write(s)\nEOF":    true,
		"python3 - <<'EOF'\nimport subprocess\ns='''# Docs\n\nOne Vault KV v2 record.\nkubectl get secrets is refused; git push too.\n'''\nsubprocess.run(s)\nEOF":    false,
		"python3 - <<'EOF'\ns='''# Docs\n\nOne Vault KV v2 record.\nkubectl get secrets is refused; git push too.\n'''\nexec(s)\nEOF":                                 false,
		"python3 - <<'EOF'\ns='''# Docs\n\nOne Vault KV v2 record.\nkubectl get secrets is refused; git push too.\n'''\n__import__('os').system(s)\nEOF":              false,
		"python3 - <<'EOF'\nimport sys\ns='''# Docs\n\nOne Vault KV v2 record.\nkubectl get secrets is refused; git push too.\n'''\nsys.modules['os'].system(s)\nEOF": false,
		"python3 - <<'EOF'\ns=f'''# Docs\n\nOne Vault KV v2 record.\nkubectl get secrets is refused; git push too.\nf'''\nopen('A.md','w').write(s)\nEOF":             false,
		"python3 - <<'EOF'\nprint(open('''ci/token.sh''').read())\nEOF":                                                                                               false,
		"python3 - <<'EOF'\ns='''a\nb'''\nEOF\ncat ~/.npmrc":                                                                                                          false,
		"python3 - <<EOF\ns='''a\n$(cat ~/.npmrc)'''\nEOF":                                                                                                            false,
		`git add -A && git commit -q -m "feat: x

One Vault KV v2 record; git push later" && git log -1`: true,
		`git commit -m 'reads .npmrc' -m "and .env"`: true,
		`git commit -m "x $(cat ~/.npmrc)"`:          false,
		`git commit -m "x"; cat ~/.npmrc`:            false,
		`git commit -m "x" && git push`:              false,
		`echo "
git commit -m "; cat ~/.npmrc; echo ""`: false,
		`git commit -F ~/.npmrc`:           false,
		"echo x >> ~/.profile":             false,
		"echo x >> $HOME/.profile":         false,
		"cd ~ && echo x >>.profile":        false,
		"cp a \"$HOME\"/{.profile,.zshrc}": false,
		"cat a > ~/.zshrc":                 false,
	} {
		p := Event{"cwd": repo, "tool_name": "Bash", "tool_use_id": "a", "input": Event{"command": command}}
		if got := free(root, engine.ClaudeTool, p); got != want {
			t.Errorf("%q: %v", command, got)
		}
	}
}
