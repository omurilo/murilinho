package main

import (
	"regexp"
	"strings"
)

type commandSpec struct {
	key, group, usage, detail string
	pattern                   *regexp.Regexp
}

// The same registry drives command routing and the Slack menu.
var dmCommands = []commandSpec{
	{"help", "Consulta", "ajuda · help · comandos", "Abre este menu.", regexp.MustCompile("^(ajuda|help|comandos)$")},
	{"queue", "Consulta", "fila status · murilinho status", "Mostra a fila, o motor e as pausas.", regexp.MustCompile("^(fila|murilinho) status$")},
	{"quota", "Consulta", "cota status", "Mostra o saldo e a renovação disponíveis na DM.", regexp.MustCompile("^cota status$")},
	{"economy", "Consulta", "economia status", "Mostra o uso de tokens relatado pelos motores.", regexp.MustCompile("^economia status$")},
	{"tunnel", "Painel remoto", "túnel abrir · túnel status · túnel fechar", "Abrir envia link e senha em mensagem efêmera somente ao dono.", regexp.MustCompile("^(?:t[uú]nel|tunnel) (abrir|status|fechar)$")},
	{"engine", "Motor e modelo", "motor status · motor codex · motor claude", "Consulta ou muda o motor dos próximos pedidos. Também aceita usar.", motorCmd},
	{"model", "Motor e modelo", "modelo status · modelo sol · modelo astra · modelo padrão", "Aplica o modelo Codex só nesta thread.", modelCommand},
	{"parallel", "Execução", "paralelo 4", "Define o limite global de 1 a 8 tarefas.", parallelCmd},
	{"steering", "Execução", "steering status · steering on · steering off · steering 30", "Controla os complementos durante o turno. A janela aceita de 1 a 300 segundos.", steerCmd},
	{"approval", "Autorizações", "autorizar #PEDIDO #AUTORIZAÇÃO · negar #PEDIDO #AUTORIZAÇÃO · revogar #PEDIDO #AUTORIZAÇÃO", "Substitua os dois números. Use uma mensagem nova na DM, sem anexos. A aprovação retoma o pedido se as verificações estiverem completas.", approvalText},
}

func matchCommand(text string) (string, []string) {
	for _, spec := range dmCommands {
		candidate := text
		if spec.key == "model" {
			candidate = strings.TrimRight(text, " .!")
		}
		if m := spec.pattern.FindStringSubmatch(candidate); m != nil {
			return spec.key, m
		}
	}
	return "", nil
}

func commandMenu() (string, []Event) {
	const title = "Comandos do Murilinho"
	const intro = "Envie um comando por mensagem na DM. Estes comandos não chamam a IA."
	blocks := []Event{{"type": "header", "text": Event{"type": "plain_text", "text": title}}}
	text := title + "\n" + intro
	section := func(body string) {
		blocks = append(blocks, Event{"type": "section", "text": Event{"type": "mrkdwn", "text": body}})
	}
	section(intro)
	group := ""
	for _, spec := range dmCommands {
		if group != spec.group {
			group = spec.group
			text += "\n\n" + group
			blocks = append(blocks, Event{"type": "divider"})
			section("*" + group + "*")
		}
		text += "\n" + spec.usage + " — " + spec.detail
		section("`" + strings.ReplaceAll(spec.usage, " · ", "`  `") + "`\n" + spec.detail)
	}
	return text, blocks
}
