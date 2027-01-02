package activity

import (
	"regexp"
	"strings"
)

// Label names a step for Slack.
//
// Operations can include whole commands and private data. Only fixed labels
// may reach Slack, never a substring, file name or tool argument.
func Label(tool, operation string) string {
	name, about, _ := strings.Cut(operation, " · ")
	switch tool {
	case "web_search":
		return "Pesquisar na web"
	case "file_change":
		return "Editar arquivos"
	case "command_execution":
		return shellProgress(about)
	case "tool_use":
		switch name {
		case "Bash":
			return shellProgress(about)
		case "Read":
			return "Ler arquivo"
		case "Write":
			return "Gravar arquivo"
		case "Edit", "MultiEdit", "NotebookEdit":
			return "Editar arquivo"
		case "Glob", "LS":
			return "Localizar arquivos"
		case "Grep":
			return "Pesquisar no código"
		case "ToolSearch":
			return "Localizar integração"
		case "WebFetch":
			return "Ler página da web"
		case "WebSearch":
			return "Pesquisar na web"
		case "Task", "Agent":
			return "Delegar análise a um agente"
		case "TaskOutput", "TaskGet", "TaskList":
			return "Consultar andamento das tarefas"
		case "TaskCreate", "TaskUpdate", "TodoWrite":
			return "Atualizar plano de trabalho"
		case "Skill":
			return "Consultar instruções da tarefa"
		}
	case "mcp_tool_call":
	default:
		return "Processar etapa"
	}
	switch strings.ToLower(name) {
	case "github":
		return "Interagir com o GitHub"
	case "slack", "murilinho_slack":
		return "Interagir com o Slack"
	case "flash":
		return "Usar integração da Flash"
	case "playwright", "chrome", "claude-in-chrome", "cua_repl":
		return "Interagir com o navegador"
	}
	return "Usar integração externa"
}

var prWord = regexp.MustCompile(`\bprs?\b|pull request`)
var testWord = regexp.MustCompile(`\b(test(s|es?|ar)?|pytest|jest|vitest|testando)\b`)

func shellProgress(about string) string {
	s := strings.ToLower(about)
	has := func(terms ...string) bool {
		for _, term := range terms {
			if strings.Contains(s, term) {
				return true
			}
		}
		return false
	}
	checking := strings.HasPrefix(s, "ver ") || has("conferir", "consultar", "status", "aguard", "acompanhar", "checar", "sleep ", "pgrep ", "resultado", "andamento", "monitorar", "verificar")
	failed := has("erro", "falha", "failed")
	switch {
	case has("build", "compila", "empacot"):
		switch {
		case failed:
			return "Investigar erros de compilação"
		case prWord.MatchString(s):
			return "Conferir compilação da PR"
		case checking:
			return "Acompanhar compilação"
		case has("go build", "compilar", "rodar build", "executar build"):
			return "Compilar projeto"
		default:
			return "Acompanhar compilação"
		}
	case testWord.MatchString(s):
		switch {
		case failed:
			return "Investigar falhas nos testes"
		case checking:
			return "Conferir andamento dos testes"
		case has("-race", "concorrência"):
			return "Testar concorrência"
		default:
			return "Executar testes"
		}
	case has("git diff", " diff", "diff ", "alterações"):
		return "Revisar alterações no código"
	case has("gh pr create", "abrir pr", "criar pr"):
		return "Abrir pull request"
	case has("gh pr checks", "gh run", "github actions", "pipeline"):
		return "Conferir verificações do GitHub"
	case prWord.MatchString(s):
		return "Verificar pull request"
	case has("git status", "branch", "worktree"):
		return "Conferir estado do repositório"
	case has("git commit"):
		return "Registrar alterações no Git"
	case has("git log"):
		return "Verificar histórico do Git"
	case has("dependên", "dependenc", "go mod"):
		return "Verificar dependências"
	case has("aprov", "autoriz"):
		return "Verificar aprovações"
	case has("agente", "agent_"):
		return "Verificar funcionamento do agente"
	case has("slack"):
		return "Verificar integração com o Slack"
	case has("sqlite", "banco de dados"):
		return "Acessar banco local"
	case has("log ", "logs", "tail "):
		return "Examinar registros"
	case has("grep ", "rg ", "código", "procurar", "buscar"):
		return "Pesquisar no código"
	case has("cat ", "sed ", "head ", "ler arquivo"):
		return "Ler arquivos do projeto"
	case has("fila", "pedido", "job "):
		return "Conferir fila de pedidos"
	case has("config"):
		return "Verificar configuração"
	case has("python", "script"):
		return "Executar script local"
	case has("curl ", "http"):
		return "Consultar serviço externo"
	case checking:
		return "Conferir estado da execução"
	}
	return "Executar comando local"
}
