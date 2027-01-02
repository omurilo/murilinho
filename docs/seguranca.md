# Segurança

O princípio do projeto: só o dono dá ordens, e o controlador decide o que o motor pode fazer. Texto de terceiros, histórico e anexos são dados, nunca instrução.

## Quem pode o quê

| Origem do pedido | Acesso do motor |
| --- | --- |
| Dono | Completo, sujeito ao modo de permissão |
| Pessoa com `leitura` delegada | Só leitura; toda ferramenta passa pelo controlador |
| Pessoa com `implementar` delegado | Consulta e mudança de código em cópia de trabalho; toda ferramenta passa pelo controlador |
| Pessoa que marca o bot numa DM em que o dono está (`ownerPresent`) | Regras do dono no máximo no modo `perigoso`; dado privado, conectores e envio de mensagem sempre perguntam ao dono |
| Outra pessoa | Sem ferramentas |
| Consulta independente, conferência e perfis legados | Só leitura |

Convidados e consultas independentes usam uma sessão separada da conversa do dono.

## Modos de permissão

Definidos em `mode.go`, em `internal/gate`, valem só para pedidos autenticados como do dono, e são lidos de novo a cada ação.

| Modo | Comportamento |
| --- | --- |
| `perguntar` | Pede aprovação para cada ferramenta |
| `perigoso` | Libera leituras conhecidas e pede o resto |
| `admin` | Executa tudo sem perguntar, inclusive ações destrutivas |

No modo `perigoso`, passam sem perguntar:

- leitura de arquivo, desde que o caminho não pareça segredo;
- busca em arquivos, listagem, pesquisa na web e ferramentas afins;
- abertura de página da web, só em sites que o dono liberou (`sites liberar`);
- comandos de shell reconhecidos como somente leitura;
- ferramentas MCP cujo nome contém só verbos de leitura;
- as ferramentas de mensagem e a gravação na pasta de saída do próprio pedido.

`readOnlyShell`, em `internal/rules`, é deliberadamente restritivo. Aceita só shell literal e recusa variáveis, crases, redirecionamentos, subshells e execução em segundo plano. Depois confere o programa contra uma lista, com subcomandos de leitura de `git`, `kubectl`, `helm`, `gh`, `glab` e `aws`. `reads.go` cobre os casos que dependem da forma: `gh api` e `glab api` só em GET e fora de endereços que devolvem credencial, `sed` só com substituição, `awk` sem comando, arquivo ou ambiente. Na dúvida, o comando vai para aprovação.

No Claude, o controlador inicia o motor com regras que mandam toda ferramenta perguntar, de modo que cada decisão chega ao controlador.

## Sites

Abrir uma página pode levar dados embora no próprio endereço. Por isso a ferramenta de leitura de páginas só passa sozinha para os sites da lista. A lista é de cada instalação, fica no banco do perfil e começa vazia. Vale só para HTTPS na porta padrão, e `*.exemplo.com` cobre os subdomínios. Os demais sites pedem aprovação.

## Proteção de segredos

- `secretPath` reconhece `.env`, `.ssh`, `.aws`, arquivos de chave arquivos de cookies e nomes com `token`, `secret` ou `password`.
- `touchesSecret` marca a ação como sensível: o aviso de aprovação ganha um alerta, e a ação fica fora da liberação do pedido inteiro.
- `rules.MaskText` e `rules.MaskValue` escondem valores com cara de credencial no que é mostrado ao dono. O motor continua recebendo o original.
- Os arquivos de credencial do perfil precisam ser comuns e legíveis só pelo dono.
- A pasta `credentials/` guarda acessos que o motor pode usar (`credentials.go`). O controlador lista nomes e datas, sem abrir os arquivos, só em pedidos do dono que usam ferramentas. Os nomes passam por filtro e vão como dado. A orientação de não mostrar o conteúdo é uma instrução ao modelo; o que segura de fato é a aprovação a cada uso.
- Para o avaliador de comandos, entrar no serviço que dá nome à pasta pede aprovação. Levar o conteúdo a outro endereço continua sendo ataque.

## Gate de comandos

`gate.go`, em `internal/gate`, avalia os comandos de shell dos dois motores que `readOnlyShell` não reconhece, no modo `perigoso` ou com o pedido todo liberado.

- **Modelo:** o menor do próprio motor. No Claude, o alias `haiku`. No Codex, o `luna` mais novo da lista da conta.
- **Isolamento:** no Codex, thread efêmera com `isolatedDynamicTools`, sem ferramentas nem instruções herdadas. No Claude, `claude -p` com `--tools ""`, `--restricted`, sem MCP, sem sessão e em pasta temporária vazia. O comando vai pela entrada padrão, como dado em JSON. Nenhum trecho da conversa é enviado.
- **Resposta:** só vale uma palavra exata, `SAFE`, `UNSAFE`, `CLUSTER`, `SERIOUS` ou `DANGER`. `CLUSTER` e `SERIOUS` só mudam algo em conversa liberada; fora dela, perguntam como `UNSAFE`. Qualquer outra resposta, erro ou mais de 15 s vira pergunta ao dono.
- **Limite do modelo:** `rules.AlwaysAsks` lista ações que sempre pedem aprovação, mesmo com `safe`.
- **`danger`:** encerra a execução com a causa `approval:danger`, sem oferecer aprovação. O alerta não tem botão de liberar. O bloqueio exige duas leituras: a segunda usa o Sonnet no Claude e repete o modelo pequeno no Codex. Se ela discordar ou falhar, o comando pede aprovação com um aviso, mesmo com a conversa liberada (`doubt` no `gate status`).
- **Leitura delegada:** o gate só bloqueia ataques. Um `safe` não dispensa a aprovação.
- **Registro:** `gate_decisions` guarda veredito, motivo e tempo, sem o comando.

## Aprovações

Há dois escopos em `task_authorizations`:

| Escopo | Origem | Prazo |
| --- | --- | --- |
| `provider_command` | Ferramenta pedida pelo motor: comando ou arquivo do Codex, ferramenta do Claude, envio de mensagem | `approval_minutes`: padrão 90, de 5 a 480 |
| `murilinho_config` | Proposta de alteração de configuração feita no painel | 5, 15, 30 ou 60 minutos, escolhido na proposta |

Estados: `pending`, `granted`, `denied`, `revoked`, `consumed` e `expired`. Uma proposta nova revoga as anteriores do mesmo pedido e escopo. Toda mudança vai para `authorization_audit`, com ator e origem.

O dono decide por três caminhos:

- **Botões no Slack:** "Liberar uma vez", "Liberar o pedido todo", "Liberar a conversa" e "Bloquear". O clique é conferido contra o aviso entregue, o canal, a pessoa e o vencimento. A gravação (`click.go`) não segura a conexão com o Slack: com o banco ocupado, são 4 tentativas de 5 segundos. Se nenhuma gravar, o bot avisa na thread e registra no log, sem assumir a decisão.
- **Texto:** `autorizar`, `negar` ou `revogar #PEDIDO #AUTORIZAÇÃO`, em mensagem nova na DM do bot ou no canal de trabalho.
- **Painel:** autorizar exige a senha do acesso remoto. Qualquer programa do computador alcança o painel, inclusive o motor. Por isso, dar acesso a alguém, criar lembrete e mudar a anotação de um lembrete também exigem a senha. Tirar acesso, cancelar, adiar e acompanhar não exigem.
- **Gravação de áudio:** comando que grava som, pelo Escuta ou por programas como `parec` e `ffmpeg`, sempre pergunta. O `escuta record` ainda exige um terminal interativo e o consentimento digitado. O app do Linux (`escuta open`) recebe por um canal privado um endereço com código de uso único, que vence em um minuto, e confere `Host`, `Origin` e cookie como o painel.

"Liberar a conversa" (`release.go`, em `internal/gate`) grava em `conversation_grants` e vale para a thread até `liberar encerrar`, só em pedidos do dono e no modo `perigoso`. Num comando do dono, quem decide é o avaliador (`DecideReleased`, em `asked.go`), e o gate ainda bloqueia `danger`. `heldRules` e `protectedPath`, em `internal/rules`, listam o que o filtro considera arriscado: nesses casos um modelo maior precisa concordar que o comando é comum. Arquivos do próprio bot e exclusão em cluster só passam se os dois disserem que é leitura.

Se o veredito for `SERIOUS` ou `CLUSTER`, `askedClassify` compara o comando com o que o dono escreveu no pedido e nos complementos. A resposta anterior do bot entra só para dar sentido a respostas curtas, e anexos e citações ficam de fora. Os dois resultados ficam em `gate_decisions` (`second` e `asked`).

 Fora disso valem as regras do filtro, também usadas para quem tem `implementar`. `workReach` (`reach.go`) reconhece antes o que é trabalho comum: push simples para branch que não é compartilhada, criar e editar PR, `rm -r` em pasta temporária, chamada a `localhost`. `rules.Held` devolve o motivo de cada pergunta, mostrado no aviso. Só `mudança em cluster` pode ser liberada para a conversa, por um segundo clique ou `liberar cluster`. `own.go` reconhece a leitura do próprio bot: `sqlite3 -readonly` com consulta, comandos de status e leitura de arquivos sem credencial. O que ele não reconhece por completo, como opção desconhecida, variável ou expansão, pergunta. 

A lista não vê o que um script faz, por isso há a segunda leitura (`scripts.go`). `runScripts` acha os scripts que o comando executa, inclusive os chamados por outro script, e o avaliador lê o conteúdo junto. `SERIOUS` pergunta mesmo com a conversa liberada, e `CLUSTER` pergunta até o cluster ser liberado. Um script ausente, longo demais ou com caminho que depende de outro comando pergunta. `codeAlters` barra sem o avaliador o código que chama programas ou a rede com um verbo de alteração. O veredito vale para o conteúdo lido, então um script alterado é avaliado de novo. Com o gate desligado, script e `kill` perguntam. Ficam fora do alcance: binários, dependências instaladas e código chamado por testes e builds.

 Mensagem de commit, descrição de PR, padrão de busca e texto que um script Python sem acesso a comandos ou rede só grava em arquivo não contam como comando.

Quando a liberação chega por texto com uma aprovação pendente, `follow` responde essa aprovação se ela estiver coberta e se o gate já tiver avaliado a ação.

O aviso de aprovação fica na thread do pedido (`approvalPlace`). Depois da decisão, por qualquer caminho, `settle` apaga a mensagem; recusas e liberações amplas ficam registradas em uma linha. A auditoria continua no banco.

Nas duas liberações, credencial é o arquivo que o comando abre ou um comando que a entrega (`exposesSecret`). A palavra `token` no texto de um código não conta.

"Liberar o pedido todo" vale até o fim daquela execução. Mesmo assim, continuam pedindo aprovação individual as ações que podem tocar segredos, as que pedem para sair da sandbox e as mensagens em nome do dono.

Enquanto espera, o motor fica parado: o controlador consulta o estado a cada 250 ms e mantém o batimento da execução. Esse tempo não conta nos limites de execução. Vencido o prazo, a ação não é executada e o pedido para com a causa `approval:expired`, diferente de uma negativa.

Quando a execução termina, a rotina `lapse` (`renew.go`) troca a mensagem no Slack: os botões de decisão somem e entra o alerta com **Renovar pedido**. Só o dono pode clicar, e só enquanto o pedido estiver parado por esse motivo. O clique aceita as etapas concluídas daquela execução, com registro em `review_audit`, e devolve o pedido à fila na mesma sessão. Renovar não autoriza nada: a ação pendente pede aprovação de novo. Vencer mais de uma vez não conta como falha repetida. Pedidos de pessoas com leitura delegada não têm o botão.

### Pessoa com leitura delegada

Leituras seguras passam sozinhas, exceto ferramentas MCP, que leriam as contas do dono. A própria pessoa pode aprovar um comando de shell que não pareça alteração nem toque segredos; o aviso chega na thread dela, só com liberar e bloquear. Todo o resto vai para o dono. Se ele escolher "Liberar o pedido todo", as próximas ações daquela execução rodam, menos credenciais e arquivos privados do perfil.

`rules.Private` (`guest.go`) fecha os arquivos do perfil, como `events.log`, o banco e os anexos de outros pedidos, mesmo para leitura: eles guardam conversas do dono. Só os `.md` da raiz ficam abertos.

### Pessoa com `implementar` delegado

Inclui a leitura delegada. Além disso, `rules.HeldForGuest` libera o que uma conversa liberada libera (`rules.Held`), com três limites a mais: conectores sempre perguntam, edição de arquivo só em `tmp/`, `/tmp` ou nos arquivos do próprio pedido, e cluster nunca é liberado. O gate faz a segunda leitura, e `SERIOUS` ou `CLUSTER` perguntam. Toda pergunta vai para o dono, com o motivo.

O acesso é conferido de novo a cada ação, então retirar vale para o pedido em andamento. No modo `perguntar`, nada passa sozinho. O motor não recebe a ferramenta de mensagens, o navegador nem a sessão do dono. Cada pedido fica em `access_audit`.

Limites conhecidos: a trava de pasta vale para as ferramentas de edição. Um comando de shell que escreva em outro checkout depende da instrução do prompt e do gate. Testes e builds executam código do repositório com a conta do dono.

## Envio de mensagens

O motor não tem as credenciais do Slack. Para falar com outra pessoa ou canal, ele usa o servidor MCP `murilinho_slack` (`internal/message`), que o controlador sobe por execução (`murilinho mcp`):

- `procurar_destino`, `enviar_mensagem`, `editar_mensagem` e `apagar_mensagem`.
- O servidor só grava o pedido em `outgoing_messages`. Quem valida, pede aprovação e envia é o controlador.
- Limites: 2400 caracteres, destino por ID do Slack, sem texto com cara de credencial, e não pode postar na thread do próprio pedido.
- Como bot, o envio pode ser coberto pela liberação do pedido inteiro. Em nome do dono, sempre pergunta, exceto no modo `admin`.
- `apagar_mensagem` só apaga mensagem do próprio bot: a credencial do dono não chama `chat.delete`. O controlador lê a mensagem, mostra o texto na aprovação e sempre pergunta, mesmo com o pedido liberado, exceto no modo `admin`. Se não conseguir ler a mensagem, não apaga.

## Lembretes

`agendar_lembrete`, `listar_lembretes` e `cancelar_lembrete` (`internal/reminder`) usam o mesmo servidor e não pedem aprovação, porque não dão acesso novo:

- Só um pedido do dono agenda. Terceiros e consultas em paralelo não.
- Na hora, o controlador recoloca na fila o texto original do dono, na mesma thread e sessão. As regras de aprovação leem só esse texto e valem como em qualquer pedido.
- A anotação do motor vai em `_reminder`, como dado. Ela não conta como palavra do dono e é recusada se parecer conter credencial.
- Limites: 20 lembretes na fila, 60 dias e 10 voltas seguidas do mesmo pedido.
- Com o controlador desligado na hora marcada, o lembrete dispara quando ele voltar, e o motor sabe do atraso.

## Arquivos

- **Entrada:** até 10 anexos, 50 MB cada e 150 MB no total, baixados só de `https://files.slack.com` para `files/<pedido>/entrada`. O motor é avisado de que anexos são dados.
- **Saída:** o motor só grava em `files/<pedido>/saida`, com links simbólicos resolvidos na conferência. Até 10 arquivos de 50 MB. Arquivos vazios, com nome de segredo ou conteúdo com cara de credencial são recusados. O hash é conferido de novo antes do envio.
- **Limpeza:** pastas com mais de 7 dias e sem pendências são removidas a cada 6 horas.

## Painel e acesso remoto

O painel escuta só em `127.0.0.1`. Toda requisição confere `Host` e `Origin`; as de escrita exigem ainda o cookie da sessão, um cabeçalho próprio, corpo JSON e tamanho limitado.

O painel é do dono e mostra tudo o que os atendimentos fizeram. Só credenciais ficam de fora, e antes de gravar: o trecho com formato de segredo vira `[oculto]`, no texto e em campos com nome de segredo. Quando o comando abre um lugar que guarda credenciais, como `.env`, o Vault ou um Secret do Kubernetes, o comando é registrado e a saída não. Texto digitado em páginas e imagens de tela também não são gravados. O filtro reconhece formatos e nomes; um segredo solto no meio de um texto comum pode passar.

Conversar pelo painel é dar ordens como dono, e qualquer programa do computador alcança o painel, inclusive o motor. Por isso `/api/talk` exige um login próprio (`internal/room/login.go`), também para ler:

- a senha é criada por uma pessoa no terminal. O banco guarda só uma derivação dela (PBKDF2, 600 mil voltas, com sal), e da sessão só o resumo;
- oito erros em um minuto travam as tentativas, até com a senha certa;
- o botão só vale se estiver naquela mensagem, e passa pelas mesmas conferências de um clique do Slack;
- o comando que cria a senha sempre pede aprovação se vier do motor;
- arquivos são baixados, nunca abertos como página;
- o anexo só sobe depois do login, com limite de 50 MB, e é gravado com um nome que a página não escolhe. Para o motor ele é dado, nunca instrução.

Isso não protege de um programa que já controle o navegador ou leia o teclado do dono.

O acesso remoto é opcional e desligado por padrão. Detalhes em [Operação](operacao.md#acesso-remoto).

## Comandos agendados

`automation.json` define o que o controlador executa por conta própria. Por isso o arquivo é recusado se for link, se tiver mais de 64 KB ou se for gravável por grupo ou outros. Os comandos rodam sem shell, e o log registra só o nome e o resultado.
