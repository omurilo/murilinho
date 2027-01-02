package activity

import (
	"strings"
	"testing"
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

func TestProgressLabels(t *testing.T) {
	for _, c := range [][3]string{
		{"tool_use", "Bash · Ver erros do build privado", "Investigar erros de compilação"},
		{"tool_use", "Bash · Conferir build da PR privada", "Conferir compilação da PR"},
		{"tool_use", "Bash · Ver andamento dos testes", "Conferir andamento dos testes"},
		{"tool_use", "Grep · private pattern", "Pesquisar no código"},
		{"tool_use", "Read · private path", "Ler arquivo"},
		{"command_execution", "Shell · go test -race ./...", "Testar concorrência"},
		{"command_execution", "Shell · git diff -- private", "Revisar alterações no código"},
		{"mcp_tool_call", "github · private · private", "Interagir com o GitHub"},
		{"tool_use", "private · private", "Usar integração externa"},
	} {
		if got := Label(c[0], c[1]); got != c[2] {
			t.Errorf("%s: %s", c[1], got)
		}
	}
}
