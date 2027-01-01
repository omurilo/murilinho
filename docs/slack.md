# Slack

## Credenciais

Ficam na pasta do perfil, como arquivos comuns legíveis só pelo dono. O código nunca as registra em log.

| Arquivo | Uso |
| --- | --- |
| `bot_token` | Padrão: publicar, reagir, ler histórico e baixar arquivos |
| `token` | Token de usuário do dono. Restrito a métodos de leitura. Envia mensagens só quando o dono aprova um envio em nome dele |
| `app_token` | Opcional. Só abre a conexão do Socket Mode |

## Entrada de eventos

O watcher (`watcher*.go`) usa dois caminhos ao mesmo tempo:

- **Socket Mode**, quando há `app_token` e a identidade do app é conhecida. Recebe menções, mensagens em DMs e no canal de trabalho, e cliques em botões. Se a conexão cair, tenta de novo em um minuto.
- **Polling**, sempre ativo. O intervalo é de 4 s sem socket e de 10 s com socket (5 s se houver canal de trabalho).

Cada ciclo de polling lê a DM do bot, a DM do dono consigo mesmo, o canal de trabalho, as threads ativas, as menções ao bot e ao dono e as DMs de terceiros com o bot. A cada seis ciclos, lê também as DMs pessoais do dono.

Os eventos vão para `events.log`: uma linha JSON por evento, só acréscimo, com `fsync` a cada escrita e deduplicação pelas últimas 1000 chaves. Os cursores de leitura só são salvos depois da escrita.

## Tipos de evento

| `kind` | Origem | Tratamento |
| --- | --- | --- |
| `request` | Mensagem do dono | Única fonte de instruções |
| `bot_mention` | Outra pessoa marcou o bot | Consulta isolada, sem ferramentas, salvo acesso delegado |
| `bot_dm` | Outra pessoa escreveu ao bot | Idem, e a conversa é espelhada ao dono |
| `mention` | Alguém marcou o dono em um canal | Ignorado |
| `incoming` | Mensagem de terceiro nas DMs pessoais do dono | Ignorado |

Quando o dono marca o bot dentro de uma DM pessoal, o evento vira `request` com a marca `_personal_dm`, e a resposta é desviada para uma thread na DM do bot.

## Espelho de DMs

Para cada pessoa que escreve ao bot, o watcher cria uma mensagem raiz na DM do bot com o dono e copia ali cada mensagem da conversa, marcando o dono. A postagem é registrada como pendente antes do envio, para um reinício não duplicar.

## Comandos locais

Respondidos pelo controlador, sem chamar a IA. O registro em `menu.go` (`dmCommands`) alimenta tanto o reconhecimento quanto o menu com botões.

| Comando | Efeito |
| --- | --- |
| `ajuda`, `help`, `comandos` | Menu com botões |
| `fila status`, `murilinho status` | Fila, motor e pausas |
| `cota status` | Saldo e renovação do motor |
| `economia status` | Tokens registrados localmente |
| `túnel abrir`, `status`, `fechar` | Acesso remoto ao painel |
| `motor codex`, `claude`, `status` | Motor dos próximos pedidos |
| `permissão status`, `perguntar`, `perigoso`, `admin` | Modo de aprovação de ferramentas |
| `modelos`, `modelo status`, `NOME`, `padrão` | Modelo do motor atual, para a thread ou para os novos pedidos |
| `especialistas`, `especialista NOME`, `especialista nenhum` | Lista, troca ou encerra o trabalho da thread. Só o dono |
| `modelo planejamento`, com `NOME`, `status` ou `padrão` | Modelo do agente que planeja os trabalhos. Só o dono muda |
| `modelo subagentes`, com `NOME`, `status` ou `padrão` | Modelo dos subagentes do motor em uso (`CLAUDE_CODE_SUBAGENT_MODEL` no Claude, `agents.default_subagent_model` no Codex). Só o dono muda |
| `acesso status`, `dar`, `tirar` | Acessos delegados |
| `canal aqui`, `#nome`, `status`, `desligar` | Canal de trabalho |
| `paralelo N` | Limite de tarefas simultâneas |
| `steering status`, `on`, `off`, `N` | Complementos durante o turno |
| `atualização …`, `atualizar`, `rollback` | Atualizações |
| `prazo status`, `N`, `1h30m` | Prazo das aprovações de ferramenta |
| `liberar conversa`, `cluster`, `status`, `encerrar` | Libera a thread daí em diante, menos merge, deploy, mensagens e credenciais |
| `gate status`, `on`, `off` | Análise de comandos no modo perigoso |
| `autorizar`, `negar`, `revogar #PEDIDO #AUTORIZAÇÃO` | Decisão de uma aprovação |

Regras de quem pode usar:

- Tudo é do dono por padrão.
- `permissão`, `prazo`, `liberar`, `acesso`, `túnel`, as atualizações e as decisões de aprovação exigem uma mensagem nova do dono, na DM do bot ou no canal de trabalho, sem anexos e sem edição.
- Outras pessoas só executam o que foi delegado em `acesso`: `fila`, `economia`, `modelo`, `paralelo` e `steering`. Com `leitura` ou `implementar`, os pedidos delas usam ferramentas, nos limites de [Segurança](seguranca.md). Cada uso de comando ou de `implementar` fica registrado em `access_audit`.

Os botões do menu só valem para o dono, na DM ou no canal de trabalho, e por uma janela curta depois do clique. Todo botão que altera algo pede confirmação.

Para adicionar um comando: inclua a entrada em `dmCommands` com um padrão ancorado (`^…$`), trate a chave em `command()` (`commands.go`) e, se fizer sentido no terminal, em `cli.go`.

## Canal de trabalho

`canal aqui` ou `canal #nome` grava o canal em `config`. Nele, as mensagens do dono valem como na DM do bot, sem precisar marcar o bot, e as aprovações chegam na thread do pedido. Mensagens de outras pessoas no canal não viram pedidos. A senha do túnel só sai na DM do bot.
