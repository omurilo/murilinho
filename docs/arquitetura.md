# Arquitetura

## Visão geral

```mermaid
flowchart LR
  Slack[(Slack)] -->|Socket Mode e polling| Watcher
  Watcher -->|linhas JSON| Log[events.log]
  Log -->|intake| Jobs[(engine.sqlite3)]
  Jobs --> Dispatcher
  Dispatcher --> Worker
  Worker -->|app-server| Codex[Codex CLI]
  Worker -->|stream-json| Claude[Claude Code]
  Worker -->|resposta| Jobs
  Jobs -->|deliver| Slack
  Jobs --- Painel[Painel local]
```

Tudo roda em um processo (`murilinho serve`). O watcher só grava eventos em `events.log`; a fila só lê desse arquivo. Essa separação permite reiniciar sem perder nem repetir eventos: o cursor de leitura fica no banco e só avança em linhas completas.

## Ciclo de vida do processo

| Comando | O que faz |
| --- | --- |
| `setup` | Recusa pasta de código ou perfil legado, pede as credenciais no terminal, valida as duas identidades no Slack, cria o banco, `identity.json`, `work/` e `PERSONA.md` (só se não existir). Com `setup panel`, não pede credencial e usa uma identidade fixa, em que a DM do bot é a conversa do painel (`event.PanelOnly`) |
| `start` | Remove `supervision.disabled` e sobe `serve` em segundo plano, com log em `go-engine.log`. Exige 256 MB livres em disco |
| `supervise` | Igual ao `start`, mas não faz nada se `supervision.disabled` existir. Também gera `STATUS.md` |
| `serve` | Roda o controlador neste terminal |
| `drain` | Grava `supervision.disabled` e envia SIGUSR1: para de pegar pedidos novos, espera os atuais e sai |
| `stop` | Grava `supervision.disabled` e envia SIGTERM |

`serve` segura dois bloqueios: `consumer.lock` (um só consumidor de eventos por perfil) e `go-engine.pid` (PID do controlador). Antes de atender, confere a identidade ao vivo no Slack contra a registrada no banco. Sem o Slack, compara só com o banco, e as rotinas de leitura do Slack não sobem. Ao conectar depois, `adoptPanel` passa o histórico do painel para a pessoa e o bot do Slack.

### Rotinas do serviço

`Runtime.serve` (`service.go`) lança estas rotinas. Todas passam por `Runtime.keep` (`routine.go`): erro ou pânico em uma delas não derruba o serviço nem as outras. Ela tenta de novo com espera crescente, registra em `go-engine.log` e, depois de 3 falhas seguidas, avisa o dono uma vez por dia.

Um registro que não pode ser lido, na fila ou na entrega, é separado para revisão (`quarantine`), e os seguintes continuam. O que pode já ter chegado ao Slack vira `delivery_uncertain` e não é reenviado.

| Rotina | Intervalo | Função |
| --- | --- | --- |
| `servePanel` | contínua | Painel em `127.0.0.1` |
| `Watch` | contínua | Leitura do Slack |
| `intake` | 500 ms | Leva `events.log` para a fila e expira autorizações vencidas |
| `handleTunnel` | 400 ms | Comandos do túnel |
| `completeQuota` | 1 s | Respostas de `cota status` |
| `deliver` | 350 ms | Publica respostas prontas |
| `attachment.Send` | 1 s | Envia arquivos de saída |
| `attachment.Clean` | 6 h | Remove pastas de arquivos antigas |
| `upkeep` | 10 min | Backup diário e limpeza do histórico antigo |
| `showWaits` | 20 s | Mostra, no status da thread, por que o pedido ainda espera |
| `notify` | 1 s | Avisos de pedidos em revisão |
| `models.Complete` | 1 s | Consulta os modelos do motor e responde `modelos` e `modelo NOME` |
| `lapse` | 2 s | Troca a mensagem de aprovação vencida pelo alerta com **Renovar pedido** |
| automação | conforme config | Comandos agendados e manter acordado |
| `upgrade.Watch` | 3 s | Verifica pedidos de atualização |
| `Dispatcher.Serve` | 100 ms ocioso | Reserva e executa pedidos |

### Reinício e atualização

Ao iniciar, `recoverJobs` leva todo pedido que estava `running` para `needs_review` com a causa `restart_resume`. O controlador nunca reexecuta sozinho um pedido interrompido, porque não sabe quais efeitos já aconteceram.

Na atualização, `upgrade.Watch` prepara o binário novo e o entrega ao `serve`. A troca guarda o executável anterior como `murilinho.previous` e sobe o processo novo. Se a subida falhar, o anterior é restaurado e o modo de atualização volta para manual.

Com pedidos em execução, há uma passagem de bastão (`handover.go`):

1. A versão atual para de pegar pedidos, registra os que está executando em `job_owners` e trava `engine.retiring-<pid>.pid`.
2. Ela solta o Slack, o painel, a fila e as entregas, e a nova assume tudo isso.
3. A antiga termina só os seus pedidos e sai. Aprovações e respostas passam pelo banco.
4. Se a antiga cair, a trava some. `reapRetired` encerra os motores que ela deixou e manda os pedidos dela para revisão.

O limite de paralelismo e a ordem por thread valem para as duas versões juntas. A nova precisa responder `handover-1` a `version handover`. Se não responder, ou no rollback para uma versão antiga, a troca espera os pedidos terminarem. Mudou o banco de um jeito que a versão anterior não entende? Aumente `upgrade.HandoverFormat`.

## Fluxo de um pedido

```mermaid
sequenceDiagram
  participant S as Slack
  participant W as Watcher
  participant Q as Fila (SQLite)
  participant D as Dispatcher
  participant M as Motor
  S->>W: mensagem
  W->>Q: evento em events.log, depois intake
  Note over Q: eventDecision() define ignorar, responder local ou usar IA
  D->>Q: claim (reserva)
  D->>M: prompt com persona, histórico e contexto
  M-->>D: pedido de ferramenta
  D-->>S: aprovação, quando o modo exige
  M->>D: resposta + bloco murilinho_context_v1
  D->>Q: status ready
  Q->>S: deliver publica e reage
```

### Eventos

Um `Event` é um mapa JSON com `channel`, `ts` e um `kind` entre `request`, `bot_dm`, `bot_mention`, `mention` e `incoming`. O controlador também cria eventos `system_notice`.

- **Chave de deduplicação:** `kind:channel:ts`, única na tabela `jobs`.
- **Chave de conversa:** `channel:thread`. Define a ordem e a sessão do motor.

`eventDecision()` (`intake.go`) classifica cada evento:

| Resultado | Quando |
| --- | --- |
| `ignore` | `request` que não é do dono, eventos pessoais (`incoming`, `mention`), mensagens de bots, mensagens não endereçadas ao bot, agradecimentos e texto vazio sem menção |
| `local` | Saudações e menção sem texto |
| `ai` | Pedido endereçado ao bot, com ou sem anexos |

"Endereçado ao bot" significa: DM de terceiro com o bot, pedido do dono na DM do bot ou no canal de trabalho, comando exato em thread do bot, ou menção explícita.

### Fila

`ingest` (`queue.go`) lê até 1000 linhas por ciclo. Cada evento novo vira um pedido `ignored`, `ready` (comando local já respondido) ou `pending`.

`claim` reserva um pedido quando:

- o total em execução está abaixo de `workers` (padrão 8);
- não há outro pedido da mesma conversa em execução ou entrega, nem um mais antigo aguardando;
- o motor do pedido não está em pausa por cota;
- o pedido tem pelo menos 1 s, e a conversa não recebeu outra mensagem nos últimos 1,5 s (enquanto o pedido tiver menos de 5 s).

`queueWaits` (`line.go`) repete essas condições para dizer por que cada pedido espera. Mudou uma, mude a outra. O motivo aparece no `fila status` e no status da thread, e quem está em execução mostra os que esperam por ele.

Até 7 mensagens seguintes da mesma conversa, pessoa, motor e modelo, criadas em até 5 s, entram no mesmo atendimento como `batched`.

Pedidos independentes ("em paralelo, consulta…", só do dono, sem anexos e sem termos de dependência) vão para a tabela `go_background`. Eles rodam em sessão isolada, só leitura, e não esperam a tarefa principal da conversa.

Uma mensagem que chega com a thread ocupada entra em `parallel_jobs`. Antes de perguntar ao dono, `parallel_auto.go` pede ao modelo pequeno do motor que diga se ela é só uma consulta, com uma segunda leitura para confirmar. Se for, o estado vira `consult`: o pedido roda na hora, em sessão própria com ferramentas, e as permissões da conversa e do modo admin não valem para ele. Falha, demora ou dúvida mantêm a pergunta **Processar em paralelo** ou **Aguardar a vez**.

### Estados do pedido

| Estado | Significado |
| --- | --- |
| `pending` | Aguardando a vez |
| `ignored` | Descartado por `eventDecision()` |
| `running` | Em execução no motor |
| `batched` | Agrupado em outro pedido; copia o estado final dele |
| `steering_wait` | Complemento entregue ao turno ativo |
| `retry_wait` | Aguardando o fim da pausa por cota |
| `local_tunnel`, `local_quota` | Comando local em andamento |
| `ready` | Resposta pronta para publicar |
| `sending` | Publicação em andamento |
| `done`, `failed` | Publicado |
| `delivery_uncertain` | O Slack não confirmou. Não há reenvio automático |
| `needs_review` | Parou para conferência humana |

### Execução

`perform` (`attempt.go`) conduz a tentativa em etapas: `open`, `load`, `prepare`, `ask` e `finish` (`outcome.go`). O que cada papel pode fazer fica em `policy.go`, e `policy_test.go` congela a matriz de permissões por papel e modo: uma mudança ali precisa ser intencional. A tentativa é registrada a tentativa em `job_runs`, com batimento a cada 3 s, e o prompt é montado, nesta ordem: regras fixas, persona (`PERSONA.md` para o dono; a padrão embutida para os demais), restrições de leitura quando houver, dados da revisão (`REVISAO=`), instrução do bloco `murilinho_context_v1`, contexto compartilhado do assunto, histórico do Slack e eventos.

O histórico vem de `conversations.replies`, só o que é mais novo que a última execução, limitado a 12 mensagens e 18 KB.

Quem não é o dono não tem sessão no motor. Por isso o histórico dessas pessoas inclui também o que o bot disse, marcado com `author: "você"`. Na DM com o bot entram ainda as mensagens recentes da caixa principal e a última outra thread (7 dias), porque o Slack abre uma thread nova a cada mensagem digitada ali. Se essa leitura falhar, o pedido segue com um aviso no histórico.

| | Codex | Claude |
| --- | --- | --- |
| Processo | `codex app-server --stdio` | `claude -p` com entrada e saída `stream-json` |
| Protocolo | JSON-RPC: `initialize`, `thread/start` ou `thread/resume`, `turn/start` | Mensagens de usuário em JSON; `--resume` quando há sessão |
| Só leitura | Sandbox e política de aprovação conforme o modo | `--permission-mode plan` |
| Complementos | `turn/steer` | Novas mensagens de usuário |

Cada conversa tem uma sessão por motor (tabela `sessions`), então trocar de motor não mistura os históricos. O que acompanha a troca é o contexto compartilhado: ao fim de cada resposta, o motor devolve o bloco `murilinho_context_v1` com objetivo, resumo, decisões, concluídos, pendências e referências, que o controlador guarda em `shared_handoffs` e entrega ao próximo atendimento.

Quando o Claude responde com subagentes ainda rodando, o pedido continua aberto: fechar o processo mataria os subagentes no meio. O Claude avisa quais tarefas estão vivas (`background_tasks_changed`) e abre um turno novo quando cada uma termina. O controlador publica só a última resposta. No Codex, cada subagente é uma thread do mesmo processo (`subAgentActivity`). O controlador acompanha só as que o pedido abriu e, quando a última termina, abre o turno que reúne os resultados (`provider_codex_agents.go`). Comandos de shell em segundo plano não seguram o pedido, porque um servidor local nunca terminaria.

A execução para depois de 30 minutos sem nenhum evento do motor, ou de 3 horas no total. O tempo esperando aprovação do dono não conta. Consultas em paralelo têm limite total de 30 minutos. A causa é `run:time_limit`, que pode se repetir sem travar a retomada, e o aviso traz o botão **Continuar** (`timelimit.go`, em `internal/review`), que recoloca o pedido na fila sem conceder permissão.

### Trabalhos e especialistas

Um pedido é uma mensagem. Um trabalho é o que foi pedido como um todo e atravessa vários pedidos da mesma thread. Quem o conduz é um especialista: fases em ordem, o que fecha cada uma e um roteiro de como agir. Os cinco que vêm prontos estão em `internal/works/assets/especialistas.md`, e o perfil pode trocar ou acrescentar outros em `especialistas/NOME.md`, no mesmo formato.

O motor abre o trabalho quando o pedido tem mais de uma etapa, e conduz pelas ferramentas `trabalho_abrir`, `trabalho_plano` e `trabalho_fase`. O estado fica no controlador (`desk.go`, em `internal/works`), que confere o que dá para conferir:

| Prova da fase | Como fecha |
| --- | --- |
| `texto` | Palavra do motor. O painel mostra como declarado |
| `plano` | Plano registrado e, quando é o caso, aprovado |
| `revisao` | O agente `revisor` rodou nesta fase, no Claude ou no Codex |
| `pr` | PR aberta com CI verde, lida com `gh` |
| `merge` | PR mergeada, lida com `gh` |
| `dono` | Quem pediu respondeu depois que a fase começou |

**Plano.** O modelo do pedido planeja, ou o agente `planejador`, quando `modelo planejamento` indica um mais forte. Os subagentes executam com o modelo deles. O plano segue sem pergunta, a menos que haja uma dúvida que só quem pediu resolve, um efeito sem volta ou um pedido para ver antes. O motor também pode mostrar por cautela. Nesse caso o controlador aprende: depois de cinco planos assim nos últimos 30 dias, com quatro aprovados sem mudança, ele para de mostrar por cautela.

**Fim da resposta.** Se o motor responde com o trabalho pela metade e sem dizer o que espera, ele ganha mais um turno para continuar ou registrar a espera (`settle`, em `specialist_run.go`). É só um por pedido.

**Permissões.** Trabalho, fase e plano aprovado não liberam nenhuma ação. Um especialista que só lê tem a edição de arquivos do projeto recusada. Os agentes `revisor` e `planejador` também não editam. No Claude, a ferramenta nem é oferecida. No Codex, o controlador recusa a edição quando ela pede aprovação, o que não acontece na sua área de trabalho no modo admin, e um comando de shell segue o gate nos dois motores. As aprovações de um subagente passam pelas mesmas regras do pedido. Cada pessoa tem os seus trabalhos na thread, e quem tem acesso delegado só usa os especialistas que o campo `delegado` permite. O operador é só do dono.

### O que leva a revisão

O programa do motor é procurado no `PATH` e nas pastas conhecidas, inclusive dentro do app do ChatGPT (`internal/engine/path.go`). O aviso de falha separa motor não encontrado, que não iniciou, que fechou no meio e execução interrompida.

O pedido vai para `needs_review`, com aviso e link do painel, quando há: falha de transporte ou resposta vazia do motor, contexto do Slack que não pôde ser lido, autorização inválida, negativa de Computer Use, aprovação que o motor recusou sozinho ou que venceu sem resposta, cota esgotada depois de ferramentas já terem rodado, ou reinício no meio da execução. Ação bloqueada por uma pessoa não vai para revisão: o pedido termina com a resposta de que parou. Resposta vazia também é aceita num canal com outras pessoas, se o motor declarar que não havia pedido. Na DM do bot e no canal de trabalho o aviso é uma mensagem comum. Em qualquer outra conversa ele sai efêmero, só para o dono; se o Slack recusar (o dono não está na conversa), vai para a DM do bot.

Cota esgotada sem efeitos pendentes não vai para revisão: o motor fica em pausa (`engine_pauses`) até o horário de renovação, ou por 30 minutos se o horário não for informado, e o pedido aguarda em `retry_wait`.

### Entrega

`deliverOne` (`delivery.go`) pega o pedido `ready` mais antigo, marca `sending`, confirma no banco e só então publica. O identificador da mensagem deriva da chave do evento, e o texto é cortado em 11.900 caracteres.

- Slack confirmou: `done`. O bot troca a reação por ✅, ou ⚠️ quando o resultado foi bloqueio ou revisão.
- Limite de taxa: mantém o estado e tenta de novo depois.
- Qualquer outra falha: `delivery_uncertain`, sem repetição automática.

## Painel

Uma página só (`monitor.html`), sem dependência externa, servida em `127.0.0.1` e, com o túnel, por trás da senha do acesso remoto.

| Rota | O que traz |
| --- | --- |
| `GET /api/state` | Fila, pedidos recentes, aprovações pendentes e saúde. A página consulta a cada 2 s |
| `GET /api/works`, `/api/works/N` | Trabalhos por situação e o detalhe de um, com fases, plano e pedidos (`works.go`) |
| `GET /api/metrics?days=7\|14\|30\|90` | Métricas do período, guardadas por 1 minuto (`metrics.go`) |
| `GET /api/admin`, `/api/people?q=` | Acessos, lembretes, acompanhamentos e especialistas (`admin.go`) |
| `POST /api/admin` | Muda um deles, com as mesmas regras dos comandos do Slack |
| `/api/talk`, `/api/talk/CONVERSA`, `/api/talk/files/N` | Conversas, com login próprio: ler, escrever, clicar em um botão, buscar, organizar e baixar arquivo (`talk.go`) |
| `POST /api/talk/upload` | Recebe um anexo, até 50 MB. É a única rota com corpo grande, também no túnel |

A conversa do painel (`internal/room`) é um canal que só existe no perfil. Ela guarda as mensagens em `room_messages` e responde às chamadas que o programa já faz ao Slack: o cliente (`internal/slack`) desvia para ela o que é desse canal, sem sair da máquina. Por isso fila, aprovações, histórico e entrega são os mesmos. A mensagem do dono entra na tela e na fila na mesma transação.

O anexo sobe antes da mensagem e fica em `files/painel/` com um nome aleatório. A mensagem cita o identificador, e cada um vale uma vez só. Quando o pedido começa, ele recebe uma cópia na própria pasta de entrada, como um arquivo do Slack. A limpeza apaga o que passou de 7 dias, se nenhum pedido ainda precisa. Nome, fixação e arquivamento ficam em `room_threads` e só mudam a lista.

As leituras maiores usam uma conexão só de leitura, para não segurar a trava de escrita da fila.

O dinheiro gasto não aparece: o custo que os motores informam soma a sessão inteira a cada execução.

## Banco de dados

SQLite em `engine.sqlite3`, modo WAL, driver `modernc.org/sqlite` (sem CGO). O esquema base está em `internal/store/schema.sql`. As mudanças seguintes são migrações numeradas em `migrate.go`, na mesma pasta, aplicadas em ordem, uma vez cada, com o número guardado em `PRAGMA user_version`. Antes de migrar um banco com histórico, o controlador guarda uma cópia. Migração publicada não se edita: crie a próxima.

| Grupo | Tabelas |
| --- | --- |
| Fila | `jobs`, `job_runs`, `live_turns`, `go_background`, `steering_messages`, `engine_pauses` |
| Sessões e contexto | `sessions`, `shared_handoffs`, `engine_topic_models`, `topic_models` (antiga), `engine_models`, `thread_routes` |
| Auditoria da execução | `execution_steps`, `execution_payloads`, `progress` |
| Revisão | `job_reviews`, `review_audit`, `review_guard`, `review_guard_audit`, `review_notifications`, `review_outcomes`, `history_acceptance` |
| Autorizações | `task_authorizations`, `authorization_versions`, `authorization_events`, `authorization_audit` |
| Acessos delegados | `access_grants`, `access_audit` |
| Saídas | `outgoing_messages`, `job_files` |
| Conversa do painel | `room_messages`, `room_sessions` |
| Trabalhos | `works`, `work_phases`, `work_events` |
| Configuração | `config`, `panel_audit` |

Chaves mais usadas de `config`: `motor`, `workers`, `permission_mode`, `approval_minutes`, `command_gate`, `steering_enabled`, `steering_window_seconds`, `work_channel`, `monitor_port`, `update_mode`, `update_channel`, `offset` e `go_identity`.

Não edite o banco à mão com o controlador ativo.
