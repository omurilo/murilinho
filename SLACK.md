# Conectar um perfil ao Slack

Use uma pasta privada por pessoa e por instalação. Distribua o executável, o [manifesto de exemplo](slack-manifest.yaml) e o guia. Cada instalação cria seu próprio perfil. Uma pasta em uso contém credenciais, mensagens, sessões, aprovações e histórico locais.

## Criar o app

1. Entre em [Slack Apps](https://api.slack.com/apps) e selecione **Create New App → From a manifest**. Escolha o workspace e cole o conteúdo de `slack-manifest.yaml` na aba YAML. Personalize o nome e a descrição antes de criar o app.
2. Confira em **App Home** se a aba de mensagens aceita escrita. Confira **Socket Mode** e os eventos `app_mention` e `message.im`. A conexão parte do computador e dispensa uma URL pública de eventos.
3. Em **OAuth & Permissions**, instale o app no workspace com a conta que será a proprietária do perfil. Se a instalação depender do administrador, aguarde a aprovação. Separe o **Bot User OAuth Token** e o **User OAuth Token**. Depois de alterar escopos, reinstale o app.
4. Em **Basic Information → App-Level Tokens**, gere um token para o mesmo app com o escopo `connections:write`. Esse token habilita o [Socket Mode](https://docs.slack.dev/reference/methods/apps.connections.open/). Sem ele, o watcher consulta periodicamente a API. Apenas eventos com o app e o workspace do perfil são aceitos pelo socket.

## Configurar o binário

No terminal, troque o caminho do binário pelo caminho local. Para um perfil novo, escolha uma pasta vazia fora de repositórios e pastas sincronizadas.

```sh
umask 077
mkdir -p "$HOME/.local/share/assistente-slack"
cd "$HOME/.local/share/assistente-slack"
/caminho/murilinho setup
```

No primeiro uso interativo, cole as credenciais nos campos ocultos do assistente. Se a instalação for provisionada por um gerenciador de segredos, use arquivos regulares com permissão `0600` nessa pasta. Mantenha as credenciais fora dos argumentos de linha de comando, do manifesto e das conversas.

| Arquivo | Identidade | Uso |
| --- | --- | --- |
| `bot_token` | Bot instalado | Abre a DM, responde, reage e lê as conversas acessíveis ao bot. |
| `token` | Pessoa proprietária | Pesquisa menções e lê contexto autorizado. O cliente de leitura recusa envio em nome da pessoa. |
| `app_token` | App | Abre o socket. Opcional para polling. |

O setup confere as duas identidades e o workspace, abre a DM entre a pessoa e o bot e grava os identificadores em `identity.json`. A conversa consigo mesmo é descoberta em leitura quando disponível. Personalize `PERSONA.md` no perfil e configure o motor escolhido no computador. Inicie na mesma pasta.

```sh
/caminho/murilinho start
```

Na DM do bot, envie `ajuda` para abrir o menu. Teste `fila status` para ver os pedidos e `cota status` para conferir o saldo disponível. Esses comandos funcionam sem iniciar um turno de IA. Em seguida, envie um pedido simples e um complemento na mesma thread. Para usar menções em canais, adicione o app aos canais necessários.

## Entender os acessos

- A identidade do bot usa `im:write` para [abrir a DM](https://docs.slack.dev/reference/methods/conversations.open/), `im:read` para descobrir DMs, `users:read` para [identificar o app](https://docs.slack.dev/reference/methods/bots.info/), `app_mentions:read` para menções, `reactions:write` para reações e `chat:write` para respostas e [estado da thread](https://docs.slack.dev/reference/methods/assistant.threads.setStatus/). A visualização de assistente utiliza `assistant:write`.
- Os escopos de histórico dão acesso a [respostas de threads](https://docs.slack.dev/reference/methods/conversations.replies/) nos tipos de conversa correspondentes. O usuário usa `im:read` e `mpim:read` para descobrir conversas e confirmar participação, `users:read` para nomes de exibição e `search:read` para [pesquisar menções](https://docs.slack.dev/reference/methods/search.messages/). A falta de uma permissão opcional reduz a cobertura do polling.
- Mensagens de terceiros na DM do bot são espelhadas para a pessoa proprietária. O histórico local pode conter mensagens pessoais. Restrinja o acesso ao perfil e trate backups com a mesma proteção.

## Diagnóstico

- Se o setup recusar a identidade, confira se a conta do usuário e o bot pertencem ao mesmo workspace e se o diretório não foi usado por outro perfil.
- Se apenas o polling funcionar, confira o token de app, o escopo de conexão, a identidade do app e os eventos inscritos. Um socket em outro computador pode dividir os eventos da mesma instalação.
- Se a DM responder, mas as menções não aparecerem, confira a participação do app no canal e as permissões de busca. As opções estão descritas na [referência de manifestos](https://docs.slack.dev/reference/app-manifest/).

## Canal de trabalho

O canal de trabalho usa os escopos `channels:history` e `groups:history` do manifesto. Sem eventos adicionais, o bot consulta o canal a cada poucos segundos. Para receber as mensagens na hora, inscreva o app em `message.channels` e `message.groups` em **Event Subscriptions** e reinstale se o Slack pedir. Com esses eventos, o Slack entrega ao seu computador as mensagens de todos os canais em que o bot está. O bot descarta as que não são do canal escolhido.

## Botões de aprovação

Em apps existentes, confira **Interactivity & Shortcuts** e ative **Interactivity** com **Socket Mode**. O manifesto já inclui as duas opções. O fluxo usa a conexão autenticada do app, sem URL pública para callbacks. Os cliques só valem para o proprietário, na mensagem original da DM ou do canal de trabalho, no workspace e app configurados. Sem conexão interativa, use os comandos de autorização da DM ou o painel.

O botão de liberação pede confirmação. A mensagem do Slack mostra o pedido, o motivo e a ação, com valores sensíveis ocultos. Confira no painel quando houver trechos ocultos ou cortados.

## Menu interativo

Envie `ajuda` na DM do bot após atualizar. Os novos menus usam a mesma conexão de Socket Mode e a opção Interactivity. As consultas são imediatas. Alterações de motor, modelo, paralelismo, janela de complementos e abertura ou fechamento do túnel pedem confirmação. O bot responde na thread do menu e identifica o comando escolhido. Os comandos digitados continuam disponíveis. Autorizações ficam vinculadas ao aviso de cada pedido.
