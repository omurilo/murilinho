# Documentação técnica do Murilinho

Para quem vai mexer no código. O [README da raiz](../README.md) apresenta e instala, e o [guia de uso](uso.md) tem todos os comandos; aqui está como o programa funciona por dentro.

O Murilinho é um controlador em Go, de um único processo. Ele escuta o Slack, enfileira os pedidos em SQLite, chama o Codex CLI ou o Claude Code para cada pedido e publica a resposta. Cada pessoa roda o seu, com app Slack, login de IA e pasta de perfil próprios.

| Página | Conteúdo |
| --- | --- |
| [Roadmap](roadmap.md) | Prioridades para uso pelo celular, Guardião e suporte multiplataforma |
| [Guia de uso](uso.md) | Comandos, aprovações, especialistas, acessos, painel e atualizações |
| [Escuta](escuta.md) | App de transcrição de chamadas |
| [Arquitetura](arquitetura.md) | Processo, rotinas, fluxo de um pedido, fila, motores e banco |
| [Slack](slack.md) | Entrada de eventos, tipos, comandos locais, canal de trabalho e espelho de DMs |
| [Segurança](seguranca.md) | Modos de permissão, aprovações, envio de mensagens, arquivos e acessos delegados |
| [Operação](operacao.md) | Pasta do perfil, comandos de terminal, painel, túnel, automação e atualizações |
| [Conectar o Slack](instalar-slack.md) | Criar o app do Slack, permissões e recursos de agente |
| [Versões](release.md) | Como sai uma versão, o que ela contém e como conferir |
| [Desenvolvimento](desenvolvimento.md) | Compilar, testar, empacotar, verificações de release e convenções |

## Pastas

| Pasta | O que tem |
| --- | --- |
| `cmd/murilinho` | O começo do programa, só uma chamada |
| `internal/app` | O controlador em Go, com os testes ao lado de cada arquivo |
| `internal/panel` | O painel: a página (`web/monitor.html`), a API dela e as regras de cada mudança feita por ali |
| `internal/app/assets` | A persona que vai dentro do executável |
| `internal/escuta` | O Escuta: gravação, sessões cifradas, Google Drive e a tela do Linux |
| `internal/engine` | Os motores: protocolo do Codex e do Claude Code, subagentes, cota e lista de modelos. Não conhece Slack, fila nem banco |
| `internal/rules` | As regras sobre uma ação: se só lê, se abre credencial, se muda cluster ou mexe no perfil, e a máscara de credenciais. Não conhece conversa, pedido nem banco, e não aprova nada sozinho |
| `internal/review` | Os pedidos que pararam antes do fim: causa, o que conferir, renovação e volta para a fila. Retomar não aprova nenhuma ação |
| `internal/approval` | Os pedidos de aprovação: texto, botões, prazo, quem decide, uso único e auditoria. Não executa a ação nem retoma o pedido |
| `internal/access` | Os acessos que o dono deu a outras pessoas e o registro do uso |
| `internal/reminder` | Os pedidos do dono que voltam em uma hora marcada |
| `internal/gate` | O que roda sem perguntar: modo de permissão, conversa liberada, sites da lista e o modelo pequeno que avalia comandos. Na dúvida, quem decide é o dono |
| `internal/slack` | A API do Slack: chamadas, mensagens, arquivos e o app com o manifesto. Não decide o que uma mensagem significa |
| `internal/listen` | A escuta do Slack, por socket e por consulta. Grava cada mensagem uma vez em `events.log` e entrega botões e atalhos ao programa |
| `internal/history` | A leitura das mensagens em volta de um pedido, com limite de tamanho. Lê como bot, e como o dono só depois de confirmar que ele está na conversa |
| `internal/store` | O banco SQLite: abertura, esquema, migrações, cópias e leitura de linhas |
| `internal/room` | A conversa do painel: mensagens, login e as respostas às chamadas que iriam para o Slack |
| `internal/message` | As ferramentas que o motor usa para pedir mensagens, lembretes e passos de um trabalho, e o envio depois da aprovação do dono |
| `internal/attachment` | Os arquivos de um pedido: receber, conferir antes de publicar e limpar os antigos |
| `internal/models` | O modelo de cada conversa, dos novos pedidos, dos subagentes e do planejamento |
| `internal/automation` | Os comandos agendados do perfil e manter o computador acordado |
| `internal/works` | Trabalhos e especialistas: fases, plano, provas e as ferramentas que o motor usa. Não conhece Slack nem fila, e não dá permissão. `assets/especialistas.md` traz os que vêm prontos |
| `internal/event` | O que toda parte pergunta sobre uma mensagem: quem escreveu, se é o dono, de qual conversa é e para onde vai a resposta. Guarda também quem é quem no perfil |
| `internal/activity` | O registro do que o motor fez em cada pedido, já sem credenciais, e a leitura dele pelo painel |
| `internal/remote` | O acesso ao painel de fora da máquina: túnel, senha de cada execução e a porta que só deixa passar os endereços que o programa libera |
| `internal/upgrade` | A troca da versão instalada e a volta, se a nova não iniciar. Recebe do programa como iniciar e a quem avisar |
| `internal/release` | Versões publicadas: qual é a mais nova, download e assinatura |
| `internal/base` | O objeto JSON que circula entre as áreas (`base.Object`) e utilidades pequenas, sem regra de negócio |
| `escuta/mac`, `escuta/linux` | O app de transcrição de cada sistema |
| `install` | Instalador do Mac e do Linux |
| `scripts` | Empacotamento e conferências do repositório |
| `docs` | Documentação e imagens |

## Mapa do código

Cada área vai para um pacote próprio em `internal`, uma por vez. `internal/app` usa os outros pacotes, e nenhum deles usa `internal/app`. Os arquivos sem pasta abaixo ainda ficam em `internal/app`.

| Área | Arquivos |
| --- | --- |
| Entrada e terminal | `main.go`, `cli.go` |
| Perfil, banco e identidade | `runtime.go`, `consumer.go`, `adopt.go` e `internal/store` |
| Serviço e rotinas | `service.go`, `routine.go` e `internal/automation` |
| Eventos e fila | `internal/event`: `event.go` (autor, conversa e destino), `identity.go`, `work.go` (canal de trabalho). No programa: `intake.go` (o que fazer com a mensagem), `queue.go`, `scheduler.go`, `commands.go`, `menu.go` |
| Execução nos motores | `worker.go`, `attempt.go`, `policy.go`, `quota_status.go` e `internal/engine`: `engine.go`, `codex.go`, `codex_agents.go`, `claude.go`, `approval.go`, `quota.go`, `models.go` |
| Slack | `internal/slack`: `client.go`, `send.go`, `files.go`, `app.go`, `people.go` (chamadas). `internal/listen`: `listen.go`, `socket.go`, `poll.go`, `mirror.go`, `work.go` (escuta). `internal/history`: `history.go`, `selected.go` (mensagens em volta do pedido). No programa: `slack_app.go` (botões, atalhos e a aba Início), `click.go`, `agent_actions.go`, `agent_home.go`, `delivery.go` |
| Permissões e aprovações | `internal/rules`: `rules.go` (motivos e modos), `shell.go` e `reads.go` (leituras), `always.go` (o que sempre pergunta), `released.go`, `reach.go`, `scripts.go`, `cluster.go` e `own.go` (conversa liberada), `guest.go` (pedido de outra pessoa), `text.go`, `paths.go`, `action.go`, `mask.go`. `internal/gate`: `mode.go` (modo), `gate.go` (avaliador), `asked.go` (o que o dono já pediu), `release.go` (conversa liberada) e `sites.go`. `internal/approval`: `approval.go` (proposta, decisão e uso único), `ask.go` (espera), `view.go` e `message.go` (o que o dono lê), `buttons.go`, `alert.go` (comando bloqueado). No programa: `policy.go` (papel de quem pediu), `release_talk.go`, `approval.go`, `native_slack.go`, `notice.go`, `renew.go`, `access.go` |
| Revisão e retomada | `internal/review`: `review.go` (conferências e decisões do painel), `renew.go` (aprovação vencida), `timelimit.go` (tempo esgotado). No programa: `renew.go`, `observe.go` (avisos) |
| Mensagens e arquivos | `internal/message`: `server.go` (ferramentas do motor) e `send.go` (aprovação e envio). `internal/attachment`: `files.go`. No programa: `work.go` |
| Modelos | `internal/models`: `models.go` |
| Trabalhos e especialistas | `internal/works`: `specialist.go` (definições), `prompt.go` (instruções), `work.go` (estado no banco), `desk.go` (ferramentas e provas), `line.go`, `command.go`. No programa: `specialist_run.go`, `panel_work.go` |
| Painel e acesso remoto | `internal/panel`: `panel.go` (rotas, estado e detalhes), `works.go`, `metrics.go`, `admin.go`, `decide.go`, `talk.go` e `web/monitor.html`. Conversa: `internal/room`, com `room.go` e `login.go`. No programa: `panel.go`, `observe.go`, `report.go`. Atividade: `internal/activity`, com `record.go` (gravação), `page.go` (consulta), `activity.go` (máscara e títulos) e `label.go` (nomes para o Slack). Acesso remoto: `internal/remote`, com `remote.go` (túnel e comandos) e `gate.go` (senha e endereços liberados), e `tunnel.go` no programa |
| Escuta | `internal/escuta`: `cli.go` (comandos), `record.go` (gravação), `store.go` (sessões e chaves), `drive.go`, `window.go` e `web/window.html` (app do Linux), `listener.go` (instalação no Linux), `install.go` (instalação no Mac). `escuta/`: app do Mac, transcritor e janela do Linux |
| Atualização e release | `internal/upgrade`: `updates.go` (canal, busca e pedido), `install.go` (troca do executável e volta). `internal/release`. No programa: `upgrade.go`, `handover.go`. Fora do Go: `install/`, `scripts/` |

## Como manter

Mudou o comportamento descrito aqui, atualize a página na mesma PR. Escreva só o que foi conferido no código. Na dúvida, deixe de fora: documentação errada atrapalha mais do que a falta dela.

Os arquivos desta pasta passam pelas mesmas verificações do restante do repositório. Use identificadores fictícios e evite caminhos da sua máquina, e-mails e IDs reais do Slack.
