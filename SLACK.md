# Conectar um perfil ao Slack

Use uma pasta privada por pessoa e por instalação. Distribua o executável, o [manifesto de exemplo](slack-manifest.json) e o guia. Cada instalação cria seu próprio perfil. Uma pasta em uso contém credenciais, mensagens, sessões, aprovações e histórico locais.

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

Para outra pasta, ou para mais de um perfil no mesmo Mac, defina `MURILINHO_HOME` com o caminho completo de uma pasta fora de repositórios e pastas sincronizadas, em todos os comandos:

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

Em apps existentes, confira **Interactivity & Shortcuts** e ative **Interactivity** com **Socket Mode**. O manifesto já inclui as duas opções. O fluxo usa a conexão autenticada do app, sem URL pública para callbacks. Os cliques só valem para o proprietário, na mensagem original da DM ou do canal de trabalho, no workspace e app configurados. Sem conexão interativa, use os comandos de autorização da DM ou o painel.

O botão de liberação pede confirmação. A mensagem do Slack mostra o pedido, o motivo e a ação, com valores sensíveis ocultos. Confira no painel quando houver trechos ocultos ou cortados.

## Menu interativo

Envie `ajuda` na DM do bot após atualizar. Os novos menus usam a mesma conexão de Socket Mode e a opção Interactivity. As consultas são imediatas. Alterações de motor, modelo, paralelismo, janela de complementos e abertura ou fechamento do túnel pedem confirmação. O bot responde na thread do menu e identifica o comando escolhido. Os comandos digitados continuam disponíveis. Autorizações ficam vinculadas ao aviso de cada pedido.
