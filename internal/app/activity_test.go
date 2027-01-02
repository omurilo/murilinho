package app

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"murilinho/internal/base"
	"murilinho/internal/rules"
	"murilinho/internal/store"
)

func TestRecordKeepsWorkAndHidesCredentials(t *testing.T) {
	secret := "hunter" + "2x"
	for _, s := range []string{
		`{"password": "` + secret + `"}`,
		`{\"api_key\": \"` + secret + `\"}`,
		"DB_PASSWORD=" + secret,
		"FLASH_API_KEY: '" + secret + "'",
		`{"name":"SMS_TOKEN","value":"` + secret + `"}`,
		"- name: SMS_TOKEN\n  value: " + secret,
		"postgres://app:" + secret + "@db.internal/app",
		"Authorization: Bearer " + secret,
		"-----BEGIN RSA PRIVATE KEY-----\n" + secret,
		"xoxb-" + secret,
	} {
		out, hidden := recordText(s)
		if strings.Contains(out, secret) || !hidden {
			t.Error("credential kept in", strings.ReplaceAll(s, secret, "…"))
		}
	}
	for _, s := range []string{
		"kubectl --context staging -n agents get pods -o wide",
		"commit 963557402a603a5fe2ee21daf956ca4d5f35e0d6",
		"input_tokens 1200, output 300",
		"docs/arquitetura/visao-geral-do-controlador.md",
	} {
		if out, hidden := recordText(s); hidden || out != s {
			t.Error("ordinary text hidden:", s, "=>", out)
		}
	}
	// The cut comes after the mask: a key broken by the limit has no shape left.
	long := strings.Repeat("a ", 10) + "sk-abcdefghijklmnop" // ggignore
	if out, _, cut := recordPart(long, 26); strings.Contains(out, "sk-") || !cut {
		t.Error("mask must run before the cut")
	}
}

func TestOpensSecret(t *testing.T) {
	bash := func(c string) Event { return Event{"type": "tool_use", "name": "Bash", "input": Event{"command": c}} }
	for _, c := range []string{"cat token", "cat ./bot_token", "cat .env", "head -5 deploy/secrets.yaml", "kubectl get secret x -o yaml", "vault read a/b", "jq -r .token x", "glab variable get KEY", "gh auth token", "aws ssm get-parameter --name x"} {
		if !rules.RecordsSecret(bash(c)) {
			t.Error("should drop the output of", c)
		}
	}
	for _, c := range []string{"git status", "grep -rn token gate.go", "cat release_key.go", "kubectl get pods -A", "go test ./..."} {
		if rules.RecordsSecret(bash(c)) {
			t.Error("should keep the output of", c)
		}
	}
	if !rules.RecordsSecret(Event{"input": Event{"file_path": "/work/.npmrc"}}) || rules.RecordsSecret(Event{"input": Event{"file_path": "/work/token_test.go"}}) {
		t.Error("file rule")
	}
}

func TestActivityPage(t *testing.T) {
	db, root, _ := panelFixture(t)
	if _, err := db.Exec("INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(7,1,0,1,1,'x')"); err != nil {
		t.Fatal(err)
	}
	r := Runtime{Root: root, DB: db}
	use := func(id, name string, in Event) {
		t.Helper()
		if err := r.observe(1, 7, Event{"type": "assistant", "message": Event{"content": []any{Event{"type": "tool_use", "id": id, "name": name, "input": in}}}}); err != nil {
			t.Fatal(err)
		}
	}
	result := func(id string, content any, failed bool) {
		t.Helper()
		if err := r.observe(1, 7, Event{"type": "user", "message": Event{"content": []any{Event{"type": "tool_result", "tool_use_id": id, "content": content, "is_error": failed}}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.observe(1, 7, Event{"type": "assistant", "message": Event{"content": []any{Event{"type": "text", "text": "Vou conferir a branch feat/atividade-detalhada-2026"}}}}); err != nil {
		t.Fatal(err)
	}
	use("a", "Bash", Event{"command": "kubectl get pods\n", "description": "Ver os pods"})
	result("a", []any{Event{"type": "text", "text": "api-1 Running\nAPI_KEY=abc123"}, Event{"type": "image", "source": "AAAA"}}, false) // ggignore
	use("b", "Bash", Event{"command": "cat token"})
	result("b", "plainvalue", false)
	use("c", "Edit", Event{"file_path": "/w/a.go", "new_string": "x\ny"})
	result("c", "não encontrado", true)
	use("d", "mcp__claude-in-chrome__computer", Event{"action": "type", "text": "plainvalue"})
	result("z", "plainvalue", false)

	h := panelHandler(root, db, 8765)
	get := func(path string, want int) Event {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1:8765"+path, nil))
		if w.Code != want || strings.Contains(w.Body.String(), "plainvalue") || strings.Contains(w.Body.String(), "abc123") {
			t.Fatal(path, w.Code, w.Body.String())
		}
		return base.Parse(w.Body.String())
	}
	find := func(q string) []Event { return base.Items(get("/api/activity"+q, 200)["items"]) }
	all := find("")
	if len(all) != 6 || all[5].Str("label") != "Vou conferir a branch feat/atividade-detalhada-2026" {
		t.Fatal(len(all), all)
	}
	step := map[string]Event{}
	for _, i := range all {
		if i.Str("type") == "step" {
			step[i.Str("label")] = get("/api/steps/"+strings.TrimSuffix(base.JSON(i["id"]), ".0"), 200)
		}
	}
	pods := step["Bash · Ver os pods"]
	if pods.Str("input") != "kubectl get pods\n" || !strings.Contains(pods.Str("output"), "api-1 Running") || !strings.Contains(pods.Str("output"), "[imagem não registrada]") || pods.Str("status") != "completed" {
		t.Fatal(pods)
	}
	if s := step["Bash · cat token"]; s.Str("input") != "cat token" || s.Str("output") != "" || s.Str("note") != secretNote {
		t.Fatal(s)
	}
	if s := step["Edit · /w/a.go"]; s.Str("input") != "/w/a.go\n\n+ x\n+ y" || s.Str("output") != "não encontrado" {
		t.Fatal(s)
	}
	if s := step["Resultado de ferramenta"]; s.Str("note") != orphanNote {
		t.Fatal(s)
	}
	if s := step["claude-in-chrome · computer · type"]; !strings.Contains(s.Str("input"), "text: [oculto]") {
		t.Fatal(s)
	}
	if f := find("?kind=failed"); len(f) != 1 || f[0].Str("label") != "Edit · /w/a.go" {
		t.Fatal(f)
	}
	if f := find("?q=" + url.QueryEscape("GET PODS")); len(f) != 1 {
		t.Fatal(f)
	}
	if len(find("?job=2")) != 0 || len(find("?job=1&kind=message")) != 1 {
		t.Fatal("job and kind filters")
	}
	if f := find("?before=" + base.JSON(all[2]["at"])); len(f) != 3 {
		t.Fatal("paging", len(f))
	}
	if _, err := db.Exec("UPDATE job_runs SET finished=2 WHERE id=7"); err != nil {
		t.Fatal(err)
	}
	stuck := 0
	for _, i := range find("?kind=tool") {
		if i.Str("status") == "interrupted" {
			stuck++
		}
	}
	if stuck != 1 {
		t.Fatal("a step cut with its run must not look active", stuck)
	}
	if _, err := db.Exec("INSERT INTO task_authorizations(id,job_id,proposal,scope,status,created,expires_at,actor,source) VALUES(5,1,?,'provider_command','denied',?,?,'x','x')",
		base.JSON(Event{"tool": "Bash", "cwd": "/w", "input": Event{"description": "Reiniciar o pod", "command": "kubectl delete pod x\nDB_PASSWORD=abc123"}}), store.Now(), store.Now()); err != nil { // ggignore
		t.Fatal(err)
	}
	if f := find("?kind=approval"); len(f) != 1 || f[0].Str("label") != "Bash · Reiniciar o pod" || !strings.HasPrefix(f[0].Str("detail"), "kubectl delete pod x\n") || f[0].Str("status") != "denied" {
		t.Fatal(f)
	}
	get("/api/steps/999", 404)
	get("/api/activity/../state", 404)
}
