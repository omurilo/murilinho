# Documentação técnica do Murilinho

Para quem vai mexer no código. O [README da raiz](../README.md) apresenta e instala, e o [guia de uso](uso.md) tem todos os comandos; aqui está como o programa funciona por dentro.

O Murilinho é um controlador em Go, de um único processo. Ele escuta o Slack, enfileira os pedidos em SQLite, chama o Codex CLI ou o Claude Code para cada pedido e publica a resposta. Cada pessoa roda o seu, com app Slack, login de IA e pasta de perfil próprios.

| Página | Conteúdo |
| --- | --- |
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
| `internal/app/web` | As telas: painel e Escuta do Linux |
| `internal/app/assets` | O que vai dentro do executável: banco, especialistas, persona e manifesto do Slack |
| `escuta/mac`, `escuta/linux` | O app de transcrição de cada sistema |
| `install` | Instalador do Mac e do Linux |
| `scripts` | Empacotamento e conferências do repositório |
| `docs` | Documentação e imagens |

## Mapa do código

Os arquivos abaixo ficam em `internal/app`. A próxima etapa é separar cada área em um pacote próprio.

| Área | Arquivos |
| --- | --- |
| Entrada e terminal | `main.go`, `cli.go` |
| Perfil, banco e identidade | `runtime.go`, `assets/schema.sql`, `consumer.go`, `adopt.go` |
| Serviço e rotinas | `service.go`, `automation.go` |
| Eventos e fila | `event.go`, `queue.go`, `scheduler.go`, `commands.go`, `menu.go` |
| Execução nos motores | `worker.go`, `provider.go`, `provider_codex.go`, `provider_claude.go`, `provider_quota.go`, `quota_status.go` |
| Slack | `slack.go`, `slack_app.go`, `slack_context.go`, `watcher.go`, `watcher_poll.go`, `watcher_socket.go`, `watcher_mirror.go`, `delivery.go` |
| Permissões e aprovações | `permission.go`, `approval.go`, `native.go`, `native_slack.go`, `notice.go`, `access.go` |
| Mensagens e arquivos | `message.go`, `files.go`, `work.go` |
| Trabalhos e especialistas | `assets/especialistas.md`, `specialist.go`, `specialist_work.go`, `specialist_run.go` |
| Painel e acesso remoto | `panel.go`, `panel_work.go`, `panel_metrics.go`, `panel_admin.go`, `activity.go`, `panel_review.go`, `web/monitor.html`, `remote.go`, `tunnel.go`, `observe.go`, `report.go` |
| Escuta | `escuta/` (app do Mac, transcritor e janela do Linux), `escuta_cli.go`, `escuta_record.go`, `escuta_store.go`, `escuta_drive.go`, `escuta_window.go` e `web/escuta.html` (app do Linux), `escuta_install.go` |
| Atualização e release | `updates.go`, `upgrade.go`, `release.go`, `release_key.go`, `install/`, `scripts/` |

## Como manter

Mudou o comportamento descrito aqui, atualize a página na mesma PR. Escreva só o que foi conferido no código. Na dúvida, deixe de fora: documentação errada atrapalha mais do que a falta dela.

Os arquivos desta pasta passam pelas mesmas verificações do restante do repositório. Use identificadores fictícios e evite caminhos da sua máquina, e-mails e IDs reais do Slack.
