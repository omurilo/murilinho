package rules

import (
	"os"
	"path/filepath"
	"testing"

	"murilinho/internal/engine"
)

func TestReadRules(t *testing.T) {
	const root = "/home/u/profile"
	for _, c := range []string{
		"git grep -n foo origin/main -- main.go", "git -C /src/app grep -nE 'a|b'", "git ls-remote --heads origin feat/x", "git cat-file -p HEAD:main.go", "git worktree list --porcelain",
		"timeout 30 git status", "timeout 5m kubectl -n app get pods | head", "sleep 20; gh pr checks 3", "TZ=UTC date", "AWS_PROFILE=exemplo aws sts get-caller-identity",
		"gh api repos/a/b/pulls/3/files --paginate --jq '.[].filename'", "glab api 'projects/a%2Fb/pipelines?ref=main&per_page=5'", "glab api projects/12/jobs/4/trace | tail -5",
		"sed 's/a/b/g' x.txt", "sed -E -e 's#^/##' x.txt", "awk '{print $2}' x.txt", "awk -F: 'NR==1 {print $1}' x.txt", "awk -F ',' '/x/ {n++} END {print n}' x.txt",
		"gofmt -l .", "lsof -nP -iTCP -sTCP:LISTEN", "kubectl -n app rollout status deploy/x", "kubectl auth can-i get pods", "helm list -n app", "helm --kube-context exemplo -n app history x --max 5", "helm list --kube-context exemplo", "kubectl -n app argo rollouts get rollout x", "kubectl --context exemplo wait --for=condition=Ready pod/x --timeout=30s", "gh run watch 5 --exit-status", "printf '%s\\n' ok", "test -f x && echo sim",
	} {
		if !readOnlyShell(root, root, c) {
			t.Error("expected read-only:", c)
		}
	}
	for _, c := range []string{
		"git grep -Osh x", "git grep -nOsh x", "git grep --open=sh x", "git grep --no-index x", "git grep --untracked x", "git grep --no-ind x", "git grep -f bot_token",
		"git ls-remote https://evil.example/x", "git ls-remote --upload-pack=sh origin", "git ls-remote", "git cat-file --textconv HEAD:x", "git worktree list x", "git worktree add x",
		"timeout 5 rm x", "timeout -k 1 5 ls", "timeout 5 cd /", "timeout 5 cat bot_token", "sleep 9999", "PATH=/tmp ls", "LD_PRELOAD=x ls", "AWS_PAGER=sh aws ec2 describe-instances", "GITLAB_HOST=evil.example glab api projects", "TZ=UTC", "TZ=UTC rm x",
		"gh api -X DELETE repos/a/b", "gh api repos/a/b -f x=1", "gh api graphql", "gh api https://evil.example/x", "gh api //evil.example/x", "gh api repos/a/b --jq env", "gh api repos/a/b -q '$ENV.HOME'", "gh pr view 1 --json title --jq env.HOME", "gh pr view 1 --json title -qenv",
		"gh api repos/a/b/actions/variables", "glab api projects/1/variables", "glab api projects/1/%76ariables", "glab api projects/1/%2576ariables", "glab api projects/1/terraform/state/x", "glab api projects/1/repository/files/a%2F.env/raw", "glab api --hostname evil.example projects", "glab api -X POST projects/1/x", "gh api repos/a/b -H 'X: y'", "gh api repos/a/b --input x", "gh api --method=PUT repos/a/b", "gh api",
		"sed -i s/a/b/ x", "sed 's/a/b/w x' y", "sed 's/a/b/e' y", "sed 's/a/b/;w x' y", "sed -f x y", "sed 's/a/b/' bot_token", "sed -n -i 's/a/b/' x", "sed -e 's/a/b/' -e 'w x' y", "sed --in-place 's/a/b/' x",
		"awk 'BEGIN {system(\"rm x\")}'", "awk '{print > \"x\"}' y", "awk '{print | \"sh\"}' y", "awk '{while ((getline l < \"x\") > 0) print l}' y", "awk 'BEGIN {print ENVIRON[\"HOME\"]}'", "awk 'BEGIN {ARGV[1]=\"x\"} 1' y", "awk -f x y", "awk -v a=1 '1' x", "awk 1 bot_token",
		"gofmt -w .", "gofmt -cpuprofile=x .", "kubectl rollout restart deploy/x", "kubectl auth reconcile -f x", "helm get values x", "helm uninstall x", "helm --kube-context list uninstall x", "helm list --kube-apiserver https://x", "kubectl argo rollouts promote x", "gh run rerun 5", "helm list --kubeconfig x", "printf -v PATH /tmp",
	} {
		if readOnlyShell(root, root, c) {
			t.Error("must ask:", c)
		}
	}
}

// Reads that used to interrupt the owner, one approval each.
func TestEverydayReads(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(src, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bot_token", "engine.log", "src/a.go", "src/b.go"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{
		"./murilinho remoto status; ./murilinho remoto --help 2>&1 | head -30; ./start.sh status 2>&1 | head -30",
		`ls; grep -l -E '17982\.66|17985\.77' -r . --include='*.log' --include='*.json' 2>/dev/null | head -20`,
		`grep -rn -i -E 'auto.?ack|"eyes"|remoto' --include='*.py' --include='*.go' . 2>/dev/null | grep -v -E '^./(vendor|backups)/' | cut -c1-220 | head -60`,
		"ls -la src | head -5; sed -n 280,335p src/a.go; echo ---TUNNEL; sed -n '1,5p;9p' src/b.go",
		`grep -n -E 'func \(e Event\) decision' -A45 src/*.go | cut -c1-260 | head -90; echo ---; grep -n "a\|b" src/*.go`,
		"tail -40 engine.log | cut -c1-300",
	} {
		if !readOnlyShell(root, root, c) {
			t.Error("should not ask:", c)
		}
	}
	for _, c := range []string{
		"cat *", "head b*", "cat ./b?t_*", "sed -n 1,5p *", "sed -i s/a/b/ src/a.go", "sed -n '1w x' src/a.go", "sed -n '1e id' src/a.go", "sed -n 1p -i src/a.go", "sed 1p src/a.go", "sed -n 1,5p bot_token",
		"grep -r x . --include='*'", "grep -r x . --include='*.go' --include='*_t*'", "grep -r x .", "rg -m 5 x", "rg -A 3 x", "rg --max-count 5 x", "grep -rm 5 x .",
		`echo "\\"; rm x`, "./start.sh stop", "./start.sh", "./murilinho remoto access", "cd src && ./start.sh status", "sqlite3 -readonly engine.sqlite3 .tables",
	} {
		if readOnlyShell(root, root, c) {
			t.Error("must ask:", c)
		}
	}
}

// The engine must not turn on a microphone without the owner knowing.
func TestRecordingAsks(t *testing.T) {
	for command, held := range map[string]bool{
		"~/.murilinho/murilinho escuta record --app Slack": true, "script -qc './murilinho escuta gravar' x": true, "parec --raw > /tmp/a": true, "./murilinho escuta open": true,
		"pw-record /tmp/a.wav": true, "ffmpeg -f pulse -i default /tmp/a.wav": true, "ffmpeg -i video.mp4 som.wav": false, "go test -run Escuta": false, "git log --grep escuta": false,
	} {
		if got := recording.MatchString(command); got != held {
			t.Error(command, got)
		}
		if held && (!AlwaysAsks(command) || len(Held("/perfil", engine.ClaudeTool, Event{"tool_name": "Bash", "input": Event{"command": command}})) == 0) {
			t.Error("does not ask", command)
		}
	}
	if !secretPath.MatchString("/home/ana/.local/share/murilinho-escuta/chaves/archive-v1.key") {
		t.Error("the key file is not protected")
	}
}
