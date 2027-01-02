package rules

import "testing"

func TestOpensSecret(t *testing.T) {
	bash := func(c string) Event { return Event{"type": "tool_use", "name": "Bash", "input": Event{"command": c}} }
	for _, c := range []string{"cat token", "cat ./bot_token", "cat .env", "head -5 deploy/secrets.yaml", "kubectl get secret x -o yaml", "vault read a/b", "jq -r .token x", "glab variable get KEY", "gh auth token", "aws ssm get-parameter --name x"} {
		if !RecordsSecret(bash(c)) {
			t.Error("should drop the output of", c)
		}
	}
	for _, c := range []string{"git status", "grep -rn token gate.go", "cat release_key.go", "kubectl get pods -A", "go test ./..."} {
		if RecordsSecret(bash(c)) {
			t.Error("should keep the output of", c)
		}
	}
	if !RecordsSecret(Event{"input": Event{"file_path": "/work/.npmrc"}}) || RecordsSecret(Event{"input": Event{"file_path": "/work/token_test.go"}}) {
		t.Error("file rule")
	}
}
