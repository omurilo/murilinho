package app

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"murilinho/internal/access"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/models"
	"murilinho/internal/slack"
)

type commandSpec struct {
	key, group, usage, detail string
	pattern                   *regexp.Regexp
}

// The same registry drives command routing and the Slack menu.
var dmCommands = []commandSpec{
	{"help", "Consulta", "ajuda · help · comandos", "Abre este menu.", regexp.MustCompile("^(ajuda|help|comandos)$")},
	{"queue", "Consulta", "fila status · murilinho status", "Mostra a fila, o motor e as pausas. Use agente ajuda para rotinas, memória e acompanhamento, e especialistas para ver quem conduz os trabalhos com fases.", regexp.MustCompile("^(fila|murilinho) status$")},
	{"quota", "Consulta", "cota status", "Mostra os dois motores. Filtre com cota status claude ou cota status codex.", regexp.MustCompile("^cota status(?: (claude|codex))?$")},
	{"economy", "Consulta", "economia status", "Mostra o uso de tokens relatado pelos motores.", regexp.MustCompile("^economia status$")},
	{"tunnel", "Painel remoto", "túnel abrir · túnel status · túnel fechar", "Abrir envia link e senha em duas mensagens efêmeras somente ao dono.", regexp.MustCompile("^(?:t[uú]nel|tunnel|remoto) (abrir|status|fechar)$")},
	{"engine", "Motor e modelo", "motor status · motor codex · motor claude", "Consulta ou muda o motor dos próximos pedidos. Também aceita usar.", motorCmd},
	{"permission", "Motor e modelo", "permissão status · permissão perguntar · permissão perigoso · permissão admin", "Perguntar pede cada ação. Perigoso libera só leituras conhecidas. Admin executa tudo sem perguntar, inclusive ações destrutivas.", gate.ModeCmd},
	{"gate", "Motor e modelo", "gate status · gate on · gate off", "No modo perigoso, um modelo pequeno avalia comandos que o filtro não reconhece. Leitura roda, alteração pede aprovação e ataque é bloqueado. Páginas da web também pedem, menos as da lista desta instalação: sites status, sites liberar DOMÍNIO e sites tirar DOMÍNIO.", gate.SwitchCmd},
	{"sites", "Motor e modelo", "", "", gate.SitesCmd},             // shown with gate: Slack allows 50 blocks
	{"submodel", "Motor e modelo", "", "", models.SubagentCommand}, // shown with model: Slack allows 50 blocks
	{"planmodel", "Motor e modelo", "", "", models.PlannerCommand}, // the same
	{"specialist", "Consulta", "", "", specialistCmd},              // shown with queue
	{"model", "Motor e modelo", "modelos · modelo status · modelo padrão · modelo subagentes", "Lista os modelos do motor atual disponíveis na sua conta. Em uma thread, vale só para ela. Fora de uma thread, vale para os novos pedidos. Subagentes do Claude podem ter um modelo próprio, e o plano dos trabalhos também: modelo planejamento NOME.", models.Command},
	{"access", "Acessos", "acesso status · acesso dar @pessoa leitura · acesso dar @pessoa leitura 2h · acesso dar @pessoa implementar 7d · acesso tirar @pessoa leitura · acesso tirar @pessoa tudo", "Delega um acesso a outra pessoa, com prazo opcional em m, h ou d. Leitura libera ferramentas só para consulta. Implementar libera também mudança de código, push em branch de trabalho e PR. Os demais são fila, economia, modelo, paralelo e steering. Sem acesso, só você executa.", access.Cmd},
	{"work", "Canal de trabalho", "canal status · canal desligar · canal aqui · canal #nome", "No canal escolhido, leio suas mensagens sem menção. Para escolher, envie  canal aqui dentro dele.", workCmd},
	{"parallel", "Execução", "paralelo 4", "Escolha o limite de tarefas ou digite paralelo N. O padrão é 8. Valores maiores consomem mais recursos.", parallelCmd},
	{"steering", "Execução", "steering status · steering on · steering off · steering 30", "Controla os complementos durante o turno. A janela aceita de 1 a 300 segundos.", steerCmd},
	{"updates", "Atualizações", "atualização status · atualizar · atualização auto · atualização manual · atualização canal beta · atualização canal estável · rollback", "Troca de versão após concluir os pedidos ativos. Rollback pausa a atualização automática.", regexp.MustCompile("^(atualizar|rollback|atualiza(ção|cao) (status|manual|auto|canal (beta|est[aá]vel)))$")},
	{"talk", "Autorizações", "liberar conversa · liberar cluster · liberar status · liberar encerrar", "Na thread de um pedido, aquela conversa para de perguntar: edições, comandos, commits, push em branch de trabalho e PRs. Merge, deploy, mensagens e credenciais continuam perguntando.", talkCmd},
	{"approval_ttl", "Autorizações", "prazo status · prazo 90 · prazo 1h30m", "Tempo que um pedido de aprovação de ferramenta espera por você. O padrão é 1h30min. Aceita de 5 minutos a 8 horas.", approval.TTLCmd},
	{"approval", "Autorizações", "autorizar #PEDIDO #AUTORIZAÇÃO · negar #PEDIDO #AUTORIZAÇÃO · revogar #PEDIDO #AUTORIZAÇÃO", "Substitua os dois números. Use uma mensagem nova na DM, sem anexos. A aprovação retoma o pedido se as verificações estiverem completas.", approval.DecisionCmd},
}

func matchCommand(text string) (string, []string) {
	for _, spec := range dmCommands {
		candidate := text
		if spec.key == "model" || spec.key == "submodel" || spec.key == "planmodel" {
			candidate = strings.TrimRight(text, " .!")
		}
		if m := spec.pattern.FindStringSubmatch(candidate); m != nil {
			return spec.key, m
		}
	}
	return "", nil
}

func commandMenu(job int64) (string, []Event) {
	const title = "Comandos do Murilinho"
	intro := homeWords("Toque em um botão ou envie o comando na DM. As respostas ficam nesta thread, sem usar IA.")
	blocks := []Event{{"type": "header", "text": Event{"type": "plain_text", "text": title}}}
	text := title + "\n" + intro
	section := func(body string) {
		blocks = append(blocks, Event{"type": "section", "text": Event{"type": "mrkdwn", "text": body}})
	}
	section(intro)
	group := ""
	for _, spec := range dmCommands {
		// Without Slack there is no channel to choose nor other people to serve.
		if spec.usage == "" || event.PanelOnly() && base.In(spec.key, "work", "access") {
			continue
		}
		spec.detail = homeWords(spec.detail)
		if group != spec.group {
			group = spec.group
			text += "\n\n" + group
			blocks = append(blocks, Event{"type": "divider"})
			section("*" + group + "*")
		}
		text += "\n" + spec.usage + " — " + spec.detail
		if job == 0 {
			continue
		}
		actions := menuActions(job, spec)
		if len(actions) == 0 {
			section("`" + strings.ReplaceAll(spec.usage, " · ", "`\n`") + "`\n" + spec.detail)
			continue
		}
		section(spec.detail)
		blocks = append(blocks, actions...)
	}
	return text, blocks
}

// Each action is bound to its delivered menu. Never use the interactive
// payload as a free-form command or as an approval.
func menuActions(job int64, spec commandSpec) []Event {
	var commands []string
	switch spec.key {
	case "queue", "quota", "economy":
		commands = []string{strings.Split(spec.usage, " · ")[0]}
	case "updates", "tunnel", "model", "engine", "permission", "gate", "steering":
		commands = strings.Split(spec.usage, " · ")
	case "work":
		commands = []string{"canal status", "canal desligar"}
	case "parallel":
		for _, i := range []int{1, 2, 3, 4, 5, 6, 7, 8, 12, 16, 24, 32} {
			commands = append(commands, fmt.Sprintf("paralelo %d", i))
		}
	default:
		return nil
	}
	plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
	var blocks []Event
	for i, cmd := range commands {
		if i%4 == 0 {
			blocks = append(blocks, Event{"type": "actions", "block_id": fmt.Sprintf("menu:%d:%s:%d", job, spec.key, i/4), "elements": []Event{}})
		}
		label := cmd
		if spec.key == "parallel" {
			label = strings.TrimPrefix(cmd, "paralelo ")
		}
		b := Event{"type": "button", "text": plain(label), "action_id": fmt.Sprintf("menu_%s_%d", spec.key, i), "value": cmd}
		if !strings.HasSuffix(cmd, " status") {
			prompt := "Executar " + cmd + "?"
			if cmd == "túnel abrir" {
				prompt = "Abrir o acesso externo ao painel e receber o link e a senha na DM?"
				if event.PanelOnly() {
					prompt = "Abrir o acesso externo ao painel? O link e a senha aparecem no terminal, com murilinho remote access."
				}
			}
			b["confirm"] = Event{"title": plain("Confirmar comando"), "text": plain(prompt), "confirm": plain("Executar"), "deny": plain("Cancelar")}
		}
		row := blocks[len(blocks)-1]
		row["elements"] = append(row["elements"].([]Event), b)
	}
	return blocks
}

func menuClick(ctx context.Context, db *sql.DB, p Event) Event {
	a := approval.OwnerClick(p)
	if a == nil || db == nil || !slack.FullTS.MatchString(a.Str("action_ts")) {
		return nil
	}
	parts := strings.Split(a.Str("block_id"), ":")
	if !(len(parts) == 4 && parts[0] == "menu" || len(parts) == 3 && parts[0] == "models") {
		return nil
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id <= 0 {
		return nil
	}
	cmd := ""
	for _, spec := range dmCommands {
		if parts[0] != "menu" || spec.key != parts[2] {
			continue
		}
		for _, row := range menuActions(id, spec) {
			if row["block_id"] != a["block_id"] {
				continue
			}
			for _, b := range base.Items(row["elements"]) {
				if b["action_id"] == a["action_id"] && b["value"] == a["value"] {
					cmd = b.Str("value")
				}
			}
		}
	}
	if key, _ := matchCommand(cmd); parts[0] == "menu" && (cmd == "" || key != parts[2] && !(key == "submodel" && parts[2] == "model")) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var raw string
	if db.QueryRowContext(ctx, "SELECT event FROM jobs WHERE id=? AND status='done' AND kind='request'", id).Scan(&raw) != nil {
		return nil
	}
	original := base.Parse(raw)
	ts := base.Map(p["container"]).Str("message_ts")
	if !event.FromOwner(original) || original.Str("channel") != base.Map(p["channel"]).Str("id") || original.Str("delivery_ts") != ts || event.Thread(original) == "" {
		return nil
	}
	if parts[0] == "models" {
		if cmd = models.Click(id, a, original); cmd == "" {
			return nil
		}
	}
	out := Event{"kind": "request", "channel": original.Str("channel"), "user": event.Owner, "thread_ts": event.Thread(original), "ts": a.Str("action_ts"), "text": cmd, "_menu_click": id}
	if original.Str("thread_ts") == "" || original.Str("thread_ts") == original.Str("ts") {
		out["_menu_root"] = true
	}
	return out
}
