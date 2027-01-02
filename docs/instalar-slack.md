# Conectar um perfil ao Slack

Este passo é opcional: o bot também funciona [só pelo painel](uso.md#usar-sem-o-slack). Um perfil criado assim se conecta depois com `murilinho drain` e `murilinho setup slack`.

Use uma pasta privada por pessoa e por instalação. Distribua o executável, o [manifesto de exemplo](../internal/slack/slack-manifest.json) e o guia. Cada instalação cria seu próprio perfil. Uma pasta em uso contém credenciais, mensagens, sessões, aprovações e histórico locais.

## Criar o app

Num perfil novo, `murilinho setup` oferece criar o app com os escopos, eventos, botões e Socket Mode já configurados.

1. Em [Slack Apps](https://api.slack.com/apps), na seção **Your App Configuration Tokens**, gere um token para o workspace e copie o Access Token. Cole no campo oculto do setup. Ele vale 12 horas, fica só na memória e não é salvo.
2. O setup cria o app e guarda o token de Socket Mode quando o Slack o fornece.
3. Na página que abrir, instale o app com a conta que será a proprietária do perfil. Se a instalação depender do administrador, aguarde a aprovação e rode `murilinho setup` de novo. O setup continua com o mesmo app.
4. Em **OAuth & Permissions**, copie o **Bot User OAuth Token** e o **User OAuth Token** para os campos seguintes.

Sem o token de configuração, tecle Enter. O navegador abre a criação do app já preenchida, e você confirma. Nesse caso, gere em **Basic Information → App-Level Tokens** um token com `connections:write`. Esse token habilita o [Socket Mode](https://docs.slack.dev/reference/methods/apps.connections.open/). Sem ele, o watcher consulta periodicamente a API.

Para criar manualmente, use **Create New App → From a manifest** com o conteúdo de `slack-manifest.json` na aba JSON.

## Atualizar um app existente

Rode `murilinho app status` para ver os escopos que faltam. `murilinho app update` pede o token de configuração, mostra o que vai acrescentar e só altera depois da sua confirmação. Nada é removido. Reinstale o app no workspace para os escopos novos valerem. Se o Slack emitir tokens novos, substitua os arquivos do perfil.

## Configurar o binário

No terminal, troque o caminho do binário pelo caminho local. O `setup` cria o perfil em `~/.murilinho`.

```sh
/caminho/murilinho setup
```

Para outra pasta, ou para mais de um perfil no mesmo computador, defina `MURILINHO_HOME` com o caminho completo de uma pasta fora de repositórios e pastas sincronizadas, em todos os comandos:

```sh
export MURILINHO_HOME="$HOME/.murilinho-equipe"
/caminho/murilinho setup
```

No primeiro uso interativo, cole as credenciais nos campos ocultos do assistente. Se a instalação for provisionada por um gerenciador de segredos, use arquivos regulares com permissão `0600` nessa pasta. Mantenha as credenciais fora dos argumentos de linha de comando, do manifesto e das conversas.

| Arquivo | Identidade | Uso |
| --- | --- | --- |
| `bot_token` | Bot instalado | Abre a DM, responde, reage e lê as conversas acessíveis ao bot. |
| `token` | Pessoa proprietária | Pesquisa menções e lê contexto autorizado. O envio em nome dela só acontece por mensagem aprovada no controlador, ou no modo admin. |
| `app_token` | App | Abre o socket. Opcional para polling. |

O setup confere as duas identidades e o workspace, abre a DM entre a pessoa e o bot e grava os identificadores em `identity.json`. A conversa consigo mesmo é descoberta em leitura quando disponível. Personalize `PERSONA.md` no perfil e configure o motor escolhido no computador. Inicie na mesma pasta.

```sh
/caminho/murilinho start
```

Na DM do bot, envie `ajuda` para abrir o menu. Teste `fila status` para ver os pedidos e `cota status` para conferir o saldo disponível. Esses comandos funcionam sem iniciar um turno de IA. Em seguida, envie um pedido simples e um complemento na mesma thread. Para usar menções em canais, adicione o app aos canais necessários.

## Entender os acessos

- A identidade do bot usa `im:write` para [abrir a DM](https://docs.slack.dev/reference/methods/conversations.open/), `im:read` para descobrir DMs, `users:read` para [identificar o app](https://docs.slack.dev/reference/methods/bots.info/), `app_mentions:read` para menções, `reactions:write` para reações e `chat:write` para respostas e [estado da thread](https://docs.slack.dev/reference/methods/assistant.threads.setStatus/). A visualização de assistente utiliza `assistant:write`.
- `files:read` e `files:write` permitem baixar os anexos dos pedidos e enviar arquivos na resposta. O token do bot só é enviado para `files.slack.com`.
- Os escopos de histórico dão acesso a [respostas de threads](https://docs.slack.dev/reference/methods/conversations.replies/) nos tipos de conversa correspondentes. O usuário usa `im:read` e `mpim:read` para descobrir conversas e confirmar participação, `users:read` para nomes de exibição e `search:read` para [pesquisar menções](https://docs.slack.dev/reference/methods/search.messages/). `chat:write` e `im:write` servem só para mensagens que você mandar enviar em seu nome. A falta de uma permissão opcional reduz a cobertura do polling.
- Mensagens de terceiros na DM do bot são espelhadas para a pessoa proprietária. O histórico local pode conter mensagens pessoais. Restrinja o acesso ao perfil e trate backups com a mesma proteção.

## Diagnóstico

- Se o setup recusar a identidade, confira se a conta do usuário e o bot pertencem ao mesmo workspace e se o diretório não foi usado por outro perfil.
- Se apenas o polling funcionar, confira o token de app, o escopo de conexão, a identidade do app e os eventos inscritos. Um socket em outro computador pode dividir os eventos da mesma instalação.
- Se a DM responder, mas as menções não aparecerem, confira a participação do app no canal e as permissões de busca. As opções estão descritas na [referência de manifestos](https://docs.slack.dev/reference/app-manifest/).

## Canal de trabalho

O canal de trabalho usa os escopos `channels:history` e `groups:history` do manifesto. Os eventos `message.channels` e `message.groups` entregam as mensagens na hora. Sem eles, o bot consulta o canal a cada poucos segundos. Com esses eventos, o Slack entrega ao seu computador as mensagens de todos os canais em que o bot está. O bot descarta as que não são do canal escolhido. Os escopos `channels:read` e `groups:read` permitem conferir em `canal status` se há outras pessoas no canal.

## Botões de aprovação

Em apps existentes, confira **Interactivity & Shortcuts** e ative **Interactivity** com **Socket Mode**. O manifesto já inclui as duas opções. O fluxo usa a conexão autenticada do app, sem URL pública para callbacks. Os cliques só valem para o proprietário, na mensagem original da DM ou do canal de trabalho ou na Home vinculada ao aviso na DM, no workspace e app configurados. Sem conexão interativa, use os comandos de autorização da DM ou o painel.

O botão de liberação pede confirmação. Depois de aprovar uma ação ou liberar um pedido, o aviso temporário sai da conversa. O painel conserva a auditoria. Bloqueios e avisos de uma conversa liberada ficam visíveis. A mensagem do Slack mostra o pedido, o motivo e a ação, com valores sensíveis ocultos. Confira no painel quando houver trechos ocultos ou cortados.

## Menu interativo

Envie `ajuda` na DM do bot após atualizar. Os novos menus usam a mesma conexão de Socket Mode e a opção Interactivity. As consultas são imediatas. Alterações de motor, modelo, paralelismo, janela de complementos e abertura ou fechamento do túnel pedem confirmação. O bot responde na thread do menu e identifica o comando escolhido. Os comandos digitados continuam disponíveis. Autorizações ficam vinculadas ao aviso de cada pedido.

## Agente no Slack

Em uma instalação existente, confira o manifesto proposto por `murilinho app update`. A atualização habilita a aba Home, solicita `commands` para os atalhos e `lists:read` para consultar listas acessíveis ao bot e acrescenta `app_home_opened`, `app_context_changed` e `agent_session_stopped`. Os atalhos existentes são preservados e podem ocupar parte das cinco vagas. Use nomes de até 25 caracteres nos atalhos. Reinstale o app depois de aprovar as mudanças. Apps antigos com `assistant_view` precisam da [migração irreversível para agent_view](https://docs.slack.dev/ai/migrating-to-agent-messaging/) para receber contexto. O atualizador preserva a declaração antiga. Os controles interativos dependem de Socket Mode.

### Home e conversas

- Abra a Home com a conta proprietária para ver a fila, as aprovações pendentes, as cotas e até 12 pedidos da DM. Durante cinco minutos após a abertura, o controlador verifica mudanças a cada 12 segundos. **Atualizar** consulta os dados novamente. Nas solicitações de ferramenta exibidas por inteiro, confira a ação antes de liberar uma vez ou bloquear. As demais abrem a mensagem original. Os outros botões abrem uma thread na DM com a lista ou o menu solicitado.
- Use os atalhos da mensagem para investigar, preparar uma resposta, criar um card, analisar um suporte ou acompanhar respostas por 24 horas. A consulta periódica da thread avisa apenas sobre respostas novas de outras pessoas, com link para a origem. Use `parar acompanhamento #123` para encerrar. A resposta fica na DM. O bot precisa de acesso à mensagem. Em DMs pessoais, o acesso alternativo de leitura exige confirmar a participação do proprietário.
- Com o agente aberto, escreva “olha isso aqui” ou “resuma a conversa aberta”. O controlador considera os identificadores de contexto que o Slack entrega junto do pedido. A leitura inicial é limitada a seis mensagens. O contexto pode faltar, especialmente em polling. Para selecionar uma mensagem exata, prefira o atalho. Para Canvas, o bot tenta baixar o documento pelo fluxo de anexos. Para listas, consulta até 20 itens com o escopo de leitura. As sugestões usam o tipo de conteúdo e, quando disponível, o nome e a finalidade do canal.
- Na DM, o motor sugere o título ao concluir. Na ausência de sugestão, o controlador usa o começo do pedido. A partir de oito segundos, a mensagem de progresso mostra a fase e até seis ações recentes, com títulos predefinidos e sem exibir comandos ou argumentos. Ações consecutivas concluídas com o mesmo título aparecem agrupadas. Falhas e ações em andamento ficam separadas. O cartão sai da conversa ao final. **Parar** interrompe o turno principal da thread e encaminha o pedido à revisão. A interrupção não desfaz efeitos externos.
- Use os botões da resposta para pedir evidências, rascunho, proposta de correção, card ou revisão pelo outro motor. 👍 e 👎 registram a última avaliação e podem sugerir uma preferência de estilo, sem aplicá-la automaticamente. Para adotar um estilo de resposta, salve explicitamente uma preferência.

### Comandos na DM do proprietário

| Exemplo | Efeito |
| --- | --- |
| `dupla claude investigue o erro` | Claude executa. Após entrega confirmada com resultado concluído, Codex revisa a resposta em sessão isolada e sem ferramentas. Inverta com `dupla codex`. O motor global permanece igual. |
| `dupla codex com testes investigue o erro` | Depois da entrega confirmada e concluída, Claude recebe uma sessão separada para revisar o código e solicitar testes. Ações que chegam ao controlador exigem decisão explícita. O segundo motor fica sem o servidor de envio de mensagens. |
| `memória checkout = Decisão registrada no card ABC-12` | Salva uma referência local com o número do pedido. `projeto checkout liste decisões` usa essa referência e até quatro resumos de pedidos concluídos do projeto. Substituir ou desativar a referência separa o histórico anterior. |
| `rotina custos = Compare o consumo desta semana com a anterior` | Salva uma rotina manual. Execute com `rodar rotina custos`. As aprovações normais continuam valendo. |
| `preferência formato = use três tópicos` | Inclui a preferência entre as oito mais recentes na DM. |
| `ver memória checkout` ou `esquecer memória checkout` | Consulta ou desativa o registro. Também aceita rotina e preferência. O histórico continua armazenado. |
| `pendências`, `o que ficou pendente ontem?`, `histórico recente` | Lista até 12 pedidos da DM com decisões, pendências e referências disponíveis. O filtro de ontem usa o dia anterior em UTC−3. |
| `acompanhar thread LINK` | Cole o link da mensagem principal ou de uma resposta. O atalho **Acompanhar assunto** faz o mesmo. |
| `acompanhar dm LINK` | Cole o link de uma mensagem da DM individual ou em grupo de que você participa. Monitora as novas mensagens do fluxo principal. Para respostas em uma thread específica, use o comando de thread. |
| `acompanhamentos` | Lista os 25 acompanhamentos ativos mais recentes, com prazo e link para o pedido. Encerre com `parar acompanhamento #123`. |
| `acompanhar pr https://github.com/ORG/REPO/pull/123` | Usa `gh` autenticado em modo de leitura. Informa o estado inicial e mudanças na thread, em intervalos de aproximadamente dois minutos. Encerra com CI aprovado sem alterações solicitadas, fechamento, merge ou 24 h. Use `parar acompanhamento #123` com o número do acompanhamento. |

Os comandos de acompanhamento de conversa são exclusivos da DM do proprietário com o bot. Se o Slack fornecer o contexto da conversa aberta, também é possível usar `acompanhar thread aqui` ou `acompanhar dm aqui`. Sem contexto, cole o link. Por 24 horas, o bot verifica novidades em intervalos de aproximadamente dois minutos e agrupa as mensagens de outras pessoas em um aviso com quantidade e link na thread do pedido. Não envia nada à origem nem usa IA para ler ou resumir as mensagens. A leitura de DM pessoal exige validar o tipo de conversa e a participação do proprietário.

### Cotas

`cota status` exibe ambos os motores. Acrescente `claude` ou `codex` para filtrar. No terminal também funciona `murilinho quota [claude|codex]`.

- Codex fornece as janelas por `account/rateLimits/read`.
- A Home e os comandos consultam `claude -p /usage` no máximo uma vez por minuto por perfil. Só importam percentuais e renovações reconhecidos de uma resposta sem turno do modelo nem custo. Se a consulta falhar ou o formato mudar, preservam as medições válidas, inclusive as informadas pelos eventos de limite da CLI. A tela interativa `/usage` varia com a conta. Em cobrança por API, o painel mostra tokens das execuções locais registradas nas últimas 24 h e o custo da última sessão quando informado. O total de tokens locais não mede o saldo da conta.
- Opcionalmente, um script de [statusLine do Claude Code](https://code.claude.com/docs/en/statusline) pode encaminhar uma cópia do JSON de entrada para `/caminho/murilinho claude-statusline` via stdin, com o perfil correto. O comando grava apenas os percentuais, vencimentos e horários de medição conhecidos. Preserve a saída do seu script existente. A instalação não altera as configurações do Claude.
- Uma janela desaparece na renovação ou após 24 h sem nova amostra. O painel identifica a hora da medição em São Paulo.
