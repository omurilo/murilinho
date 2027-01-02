package rules

import (
	"testing"

	"murilinho/internal/engine"
)

func TestReaderMayApprove(t *testing.T) {
	bash := func(cmd string) Event { return Event{"tool_name": "Bash", "input": Event{"command": cmd}} }
	for cmd, want := range map[string]bool{
		"kubectl --context prod get pods -n pay":      true,
		"kubectl logs deploy/api -n pay --tail=50":    true,
		"aws ec2 describe-instances":                  true,
		"kubectl get secret api -o yaml":              false,
		"kubectl delete pod api-1":                    false,
		"kubectl get pods | xargs kubectl delete pod": false,
		"kubectl get pods > /tmp/x":                   false,
		"kubectl exec -it api-1 -- sh":                false,
		"kubectl port-forward svc/api 8080":           false,
		"echo $(kubectl delete pod x)":                false,
		"cat .env":                                    false,
		"curl https://example.com":                    false,
		"git push":                                    false,
		"":                                            false,
	} {
		if ReaderMay(engine.ClaudeTool, bash(cmd)) != want || ReaderMay(engine.CodexCommand, Event{"command": cmd}) != want {
			t.Fatal(cmd)
		}
	}
	if ReaderMay(engine.ClaudeTool, Event{"tool_name": "Write", "input": Event{"file_path": "x"}}) || ReaderMay(engine.ClaudeTool, Event{"tool_name": "mcp__slack__read_channel", "input": Event{}}) || ReaderMay(engine.CodexFile, Event{}) || ReaderMay(engine.CodexCommand, Event{"command": "ls", "additionalPermissions": Event{}}) || ReaderMay(engine.ClaudeTool, Event{"tool_name": "Bash", "input": Event{"command": "ls", "dangerouslyDisableSandbox": true}}) {
		t.Fatal("only plain shell consults are the reader's to approve")
	}
}
