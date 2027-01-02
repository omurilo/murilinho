# Guia de uso

Tudo que o Murilinho entende e como ele se comporta. Para conhecer o projeto e instalar, comece pelo [README](../README.md). Para conectar o Slack, veja o [guia do Slack](instalar-slack.md).

- [Comandos da conversa](#comandos-da-conversa) · [Sua persona](#sua-persona) · [Canal de trabalho](#canal-de-trabalho)
- [Aprovações](#aprovações) · [Modos de permissão](#modos-de-permissão) · [Avaliador de comandos](#avaliador-de-comandos)
- [Especialistas](#especialistas) · [Modelos](#modelos)
- [Delegar acessos](#delegar-acessos) · [Mensagens para outras pessoas](#mensagens-para-outras-pessoas) · [Anexos](#anexos)
- [Painel](#painel) · [Conversar pelo painel](#conversar-pelo-painel) · [Terminal](#terminal) · [Atualizações](#atualizações)

## Comandos da conversa

| Mensagem na DM | Efeito |
| --- | --- |
| `ajuda`, `help` ou `comandos` | Abre o menu com botões por categoria. Cada toque executa o comando local na thread do menu, sem chamar a IA. |
| `fila status` | Mostra a fila local, quem espera e por quê, sem chamar IA. |
| `sites status`, `sites liberar SITE`, `sites tirar SITE` | Sites que o motor abre sem perguntar. Começa vazia. |
| `cota status` | Mostra os dois motores. Use `cota status claude` ou `cota status codex` para filtrar. |
| `economia status` | Mostra o consumo de tokens registrado localmente. |
| `túnel abrir` | Liga o acesso remoto e envia link e senha ao dono em duas mensagens efêmeras. |
| `túnel status` | Consulta o processo sem abrir um túnel nem enviar a senha. |
| `túnel fechar` | Encerra o acesso remoto e mantém o painel local. |
| `motor claude` ou `motor codex` | Seleciona o motor dos próximos pedidos. Cada motor tem sua sessão por thread. |
| `modelos` | Lista os modelos do motor atual e troca por botão. |
| `paralelo 4` | O padrão inicial é 8. Use um inteiro positivo, como `paralelo 16`, conforme a memória e a cota disponíveis. Reduzir o limite preserva os trabalhos em andamento. |
| `me lembra às 16:40 de conferir as respostas` | Agenda a volta do pedido na mesma thread. Na hora, o bot confere e responde. O computador precisa estar ligado; se não estiver, dispara quando o bot voltar. |
| `lembretes` ou `cancelar lembrete #3` | Lista ou cancela os lembretes agendados, sem chamar IA. |
| `em paralelo, analisa o resumo de vendas` | Inicia uma consulta independente. Termos de dependência como “acima” mantêm a ordem. |
| `em paralelo, consulta a fila do Murilinho` | Consulta as contagens locais em segundo plano. |

Um complemento da mesma pessoa e motor pode entrar no turno ativo nos primeiros 30 segundos. Os demais pedidos comuns aguardam a vez. Consultas independentes explícitas na DM podem terminar antes da tarefa principal. Usam somente o contexto fornecido, sem ferramentas, e não gravam na sessão principal. Se o provedor não confirmar o isolamento, a consulta vai para revisão.

O bot pode responder a terceiros em mensagens diretas ou menções. Essas consultas ficam isoladas, sem ferramentas. Se a pessoa pedir algo que exija ferramentas, o dono recebe um aviso para decidir.

## Sua persona

Um exemplo para substituir o conteúdo do arquivo inteiro

> Sou do time de pagamentos. Chame-me de Bia. Responda em português. Quando investigar um problema, comece pelo impacto e inclua a evidência mais útil. Se faltar informação, faça uma pergunta por vez. Em revisão de código, cite arquivo e linha.

Deixe fora do arquivo senhas, tokens e informações privadas de outras pessoas. A persona orienta o texto e o contexto de trabalho. As permissões continuam sujeitas ao controlador e ao provedor.

## Canal de trabalho

Escolha um canal para usar como a DM, sem mencionar o bot a cada mensagem. Convide o bot e envie `@bot canal aqui` dentro do canal, ou `canal #nome` na DM. Use `canal status` para conferir e `canal desligar` para sair.

No canal escolhido, o bot lê suas mensagens e respostas em threads, aceita os comandos e envia os botões de aprovação na thread do pedido. Aprovações de pedidos feitos em outros canais também vão para ele. O bot só recebe ordens da sua conta. Outras pessoas no canal veem as respostas e as ações enviadas para aprovação, então prefira um canal privado só com você e o bot. A senha do túnel continua sendo enviada só na DM.

## Aprovações

Quando o motor solicita uma decisão humana, a aprovação chega na própria thread do pedido, marcando o dono, com o motivo informado pelo motor e a ação em um bloco de código. Depois da decisão a mensagem some, e a próxima aparece no lugar dela. Em arquivos, mostra também o que sai e o que entra. Ações longas aparecem cortadas, com o restante em **Detalhes** no painel. Se o pedido veio de um canal com outras pessoas, a aprovação vai para o canal de trabalho ou a DM, e a thread de origem recebe um link que só o dono vê. Para decidir, use **Liberar uma vez**, **Liberar o pedido todo**, **Liberar a conversa** ou **Bloquear**, os comandos da mensagem ou os controles do painel. A aprovação pelo painel exige a senha da execução atual. A senha chega em uma mensagem separada, pronta para copiar por inteiro.

**Bloquear** encerra o pedido ali: a ação não roda e o bot responde que parou. O que ele fez antes continua feito. Para seguir de outro jeito, responda na mesma conversa.

O pedido de aprovação de ferramenta espera 1h30min por padrão. Ajuste com `prazo 90` ou `prazo 1h30m` na DM do dono, ou `./murilinho approval-ttl 90` no Terminal, de 5 minutos a 8 horas. `prazo status` mostra o valor atual. A decisão vale até o fim desse prazo e fica vinculada à execução que aguarda a resposta. Uma aprovação válida continua essa execução. Recusa, expiração ou encerramento impedem o uso posterior. A auditoria registra a decisão e o consumo separadamente.

![Pedido de aprovação no Slack, com os quatro botões](img/aprovacao.png)

Quando o prazo vence, os botões somem e a mensagem vira um alerta com **Renovar pedido**. O clique devolve o pedido à fila de onde parou, e a ação pendente pede aprovação de novo. Renovar não libera nada por si só.

Um pedido longo pode rodar por até 3 horas. Ele só para antes se o motor ficar 30 minutos sem atividade. O tempo esperando você não conta. Se parar pelo tempo, o aviso diz isso e traz **Continuar**, que retoma de onde parou, com as mesmas aprovações de antes.

Se você manda uma pergunta numa thread que já tem um pedido rodando, depois da janela de steering, ela é respondida na hora, em sessão própria. Um modelo pequeno lê a mensagem e um maior confirma que ela só consulta algo. Essa sessão não altera nada sozinha: qualquer alteração pede sua aprovação, mesmo com a conversa liberada ou no modo admin.

Nos outros casos, e quando houver dúvida, o bot pergunta só para você o que fazer: **Processar em paralelo** ou **Aguardar a vez**. A pergunta some com o clique. Em paralelo, o pedido roda na hora, em sessão própria, com o histórico da thread e o contexto compartilhado, mas sem ver o que o outro pedido está fazendo. Sem resposta, ele espera a vez, como antes.

Enquanto trabalha, o bot mostra no status da thread a etapa atual, como `Validando o build · Rodar os testes`. O status é temporário e some com a resposta. Em threads que outras pessoas leem, ele mostra só que está trabalhando.

**Liberar o pedido todo** dispensa novas perguntas até aquela execução terminar, inclusive para gravações. Ações que parecem acessar credenciais continuam perguntando. Outros pedidos não são afetados.

**Liberar a conversa** vale daquele momento em diante, sem prazo, até você enviar `liberar encerrar`. Edições, comandos, commits, push em branch de trabalho, abrir e editar PR e organizar cards rodam sem perguntar, inclusive nos próximos pedidos da thread. Se houver uma aprovação pendente que a liberação cobre, ela é respondida na hora. Vale só no modo perigoso.

Ação séria roda sem perguntar quando você a pediu na mensagem. Se você escreveu "pode mergear a 52", o merge da 52 não pergunta de novo. Respostas curtas, como "pode sim", valem para o que o bot propôs na resposta anterior. Entram aqui merge, tag, deploy, pipeline, `terraform` e mudança em cluster ou nuvem. Se você não pediu, ele pergunta.

Continuam perguntando, mesmo com pedido:

- mostrar, copiar, criar ou trocar o valor de uma credencial;
- apagar recursos em cluster, nuvem ou banco;
- push forçado, e merge que pula revisão ou checks sem você ter dito que podia pular;
- mensagens, aprovação de PR em seu nome, e conectores que falam com pessoas, apagam ou controlam o navegador;
- alterações nos arquivos do perfil do Murilinho, fora `files/`, `tmp/` e `scratchpad/`. As notas de memória do agente são livres: elas não autorizam nada.

Quem decide são modelos, que podem errar: um pequeno lê cada comando, e um maior confirma quando o filtro local desconfia ou quando a ação é séria. Se um deles falhar ou tiver dúvida, o bot pergunta. Para revisar cada ação, use `permissão perguntar`.

Mudança em cluster que você não pediu pergunta. O aviso traz **Liberar cluster na conversa**, que vale para `apply`, `patch`, `scale`, `exec` e `helm upgrade` em qualquer ambiente, inclusive produção. Apagar recursos continua perguntando. Clusters locais, com `--context kind-…` e semelhantes, não perguntam.

Numa conversa liberada, o aviso diz por que ainda pergunta. Consultar o próprio Murilinho (banco em modo leitura, log e comandos de status) não pergunta.

Um comando só roda sozinho se passar por duas leituras: a lista acima e o avaliador, que recebe também o conteúdo dos scripts que o comando executa. Se uma delas acusar, ou se o avaliador falhar, ele pergunta. O gate continua bloqueando ataques.

Isso reduz muito o risco, mas não é garantia absoluta: um programa compilado, um pacote instalado ou código do projeto chamado por testes e builds não é lido por dentro. Libere conversas em que você confia no que foi pedido.

| Comando na thread | O que faz |
| --- | --- |
| `liberar conversa` | Libera sem esperar uma aprovação |
| `liberar cluster` | Libera também mudança em cluster, depois de `liberar conversa` |
| `liberar status` | Mostra se está liberada |
| `liberar encerrar` | Volta a perguntar na próxima ação |

- O [Codex](https://developers.openai.com/codex/app-server) pode enviar comandos e alterações de arquivo com o caminho e a diferença disponíveis para conferência.
- Em pedidos comuns do proprietário, inclusive retomadas, o Claude Code inicia com `--chrome`. Com a extensão Claude in Chrome conectada, ele pode abrir e operar abas no próprio grupo. Abas já abertas fora do grupo podem ficar invisíveis. As aprovações de ferramentas continuam valendo. Leitores delegados, modo de leitura e investigações usam `--no-chrome`.
- O [Claude Code](https://code.claude.com/docs/en/agent-sdk/user-input) submete Bash, arquivos, web, skills, subagentes e MCP ao controlador. A autorização devolve os argumentos originais da ferramenta.
- A proposta oculta valores com aparência de credencial e resume conteúdos longos. O aviso informa quando há trechos ocultos ou possível acesso a credenciais. Comandos Bash aparecem sem cortes por tamanho.
- Ações do Claude que não podem ser exibidas são recusadas sem encerrar o turno. Uma recusa sua encerra a execução. Modos de leitura e investigação permanecem restritos em qualquer modo de permissão. Uma negativa definitiva do motor ou do Computer Use exige tratamento no aplicativo de origem.

Fora da DM, o bot reage só às mensagens que vai atender. Na thread em que você o marcou, os comandos exatos do menu funcionam sem nova menção. Texto livre ainda exige menção. Se a mensagem só cita o bot ao falar com outra pessoa, ele pode ficar em silêncio e reagir com ✅. Ajuda, cota, túnel, permissão e atualização funcionam só na DM e no canal de trabalho.

## Modos de permissão

Envie o comando na DM do bot, use o menu **ajuda** ou rode `./murilinho permission ask|dangerous|admin` no terminal.

| Comando | Efeito |
| --- | --- |
| permissão status | Mostra o modo atual |
| permissão perguntar | Padrão em instalações novas. Pede aprovação para cada ferramenta que o motor submeter |
| permissão perigoso | Leituras conhecidas passam e o restante pede aprovação |
| permissão admin | Executa tudo sem perguntar, inclusive ações destrutivas. Também aceita god mode |

## Avaliador de comandos

No modo perigoso, o filtro local decide primeiro. Um comando de shell que ele não reconhece, com laços, variáveis ou `awk`, passa por um modelo pequeno do próprio motor (Haiku no Claude, Luna no Codex), em uma chamada separada, sem ferramentas, sem sessão e sem a conversa. O modelo responde:

| Resultado | Efeito |
| --- | --- |
| `safe` | Só leitura. Roda sem perguntar |
| `unsafe` | Pode alterar algo. Pede aprovação |
| `danger` | Parece ataque ou prompt injection. É bloqueado, o pedido para e você recebe um alerta. Vale também com o pedido todo liberado. Só bloqueia quando duas avaliações concordam; se só uma vir ataque, você decide |

Fora de uma conversa liberada, merge, push, segredos, mensagens e outras ações conhecidas sempre pedem aprovação, mesmo que o modelo diga `safe`. Se o modelo falhar ou demorar, o bot pergunta. O modo admin não usa o gate.

O gate reduz perguntas e pega ataques que viram comando, mas pode errar. Use `gate status`, `gate on` e `gate off` na DM, ou `./murilinho gate status` no Terminal.

O modo vale para todos os pedidos do dono e é consultado a cada ação. No Claude, as decisões chegam ao controlador mesmo quando a configuração pessoal do CLI já libera a ferramenta. No Codex, os modos perguntar e perigoso mandam cada comando e edição ao controlador, com as mesmas regras do Claude. A política de aprovação do Codex vale a partir do próximo pedido.

Ao registrar uma proposta de configuração pelo painel, o bot envia à DM do proprietário o número do pedido, o número da autorização e o vencimento com fuso horário. Cada comando de aprovação ou recusa fica em uma linha separada para copiar. Confira a proposta no painel antes de responder. O bot descarta avisos que perderam a validade enquanto aguardavam envio.

## Especialistas

Quando o pedido tem várias etapas, o bot escolhe um especialista e segue as fases dele. O cartão de progresso mostra em que fase está, e a resposta termina dizendo quem conduz e o que falta.

| Especialista | Para que serve | Quem pode pedir |
| --- | --- | --- |
| desenvolvedor | Escrever e corrigir código | Você e quem tem `implementar` |
| investigador | Achar a causa de um erro ou atender suporte. Só lê | Você e quem tem acesso delegado |
| revisor | Revisar a PR de outra pessoa. Só lê | Você e quem tem acesso delegado |
| arquiteto | Comparar caminhos e propor uma solução. Só lê | Você e quem tem acesso delegado |
| operador | Mergear em lote, publicar, aplicar e migrar | Só você |

`especialistas` lista todos. Na thread, `especialista NOME` troca e `especialista nenhum` encerra o trabalho. Perguntas e recados continuam sem fase.

No desenvolvedor e no operador, o modelo do pedido planeja e os subagentes executam. Com `modelo planejamento NOME`, o plano vai para um modelo mais forte. O bot segue o plano direto e só pergunta antes quando há uma decisão sua, algo sem volta ou quando você pede para ver. Merge, deploy e mensagens continuam com as aprovações de sempre.

Para mudar um especialista ou criar outro, grave `especialistas/NOME.md` na pasta do perfil, com `quando`, `acesso` (`escrita` ou `leitura`), `delegado` (`leitura`, `implementar` ou `não`), as fases e as instruções:

```
# dados
quando: consultar o armazém de dados
acesso: leitura
delegado: leitura
- medir | Medir | números com a consulta usada | texto
- responder | Responder | conclusão em linguagem simples | texto

Confira o período antes de comparar.
```

## Modelos

Envie `modelos` na DM para ver a lista do motor atual, com um botão para cada modelo. A lista vem do Codex ou do Claude Code na hora, conforme a sua conta, e não é fixa no Murilinho.

| Mensagem | Efeito |
| --- | --- |
| `modelos` | Lista e botões do motor em uso |
| `modelo opus` | Aceita o ID ou parte do nome |
| `modelo opus aqui` | Só nesta conversa |
| `modelo opus sempre` | Novos pedidos |
| `modelo status` | Mostra a escolha atual |
| `modelo padrão` | Desfaz a escolha |
| `modelo planejamento fable` | Modelo que faz o plano dos trabalhos. Aceita `aqui`, `sempre`, `status` e `padrão` |
| `modelo subagentes sonnet` | Modelo só dos subagentes. No Codex, um nome como `luna`. Aceita `aqui`, `sempre`, `status` e `padrão` |

Sem `aqui` ou `sempre`, vale para a conversa quando enviado em uma thread, e para os novos pedidos fora dela. Cada motor guarda a própria escolha. Sem escolha, o Codex usa o Sol mais novo da lista e o Claude usa o padrão do Claude Code. No Terminal, use `murilinho model list|status|default|NOME`.

Em tarefas longas, o Claude e o Codex dividem o trabalho entre subagentes, que por padrão usam o mesmo modelo do pedido. As duas escolhas valem para o motor em uso, e cada motor guarda a sua. Com `modelo subagentes`, o pedido pode planejar em um modelo mais forte e os subagentes trabalharem em um mais econômico. Só o proprietário muda essa escolha, e ela vale a partir da próxima execução. Se o motor indicar um modelo para um subagente específico, essa indicação vale.

## Delegar acessos

Só o dono executa comandos e ferramentas. Ele pode delegar acessos a outras pessoas, na DM do bot ou no canal de trabalho.

| Mensagem do dono | Efeito |
| --- | --- |
| `acesso status` | Lista os acessos delegados e os prazos. |
| `acesso dar @pessoa leitura 2h` | Delega um acesso. O prazo é opcional e aceita `m`, `h` ou `d`. |
| `acesso dar @pessoa implementar 7d` | Deixa a pessoa pedir mudanças de código e PRs. |
| `acesso tirar @pessoa leitura` | Retira um acesso. Use `tudo` para retirar todos. Vale já para pedidos em andamento. |

Os acessos são `leitura`, `implementar`, `fila`, `economia`, `modelo`, `paralelo` e `steering`. Os cinco últimos liberam o comando local de mesmo nome por DM ou menção ao bot.

Com `implementar`, a pessoa também pede mudanças de código, em qualquer repositório. O bot trabalha numa cópia em `tmp/`, sem mexer nos seus checkouts, e pode testar, commitar, dar push em branch de trabalho, abrir ou editar PR, ler os anexos do pedido e devolver arquivos na thread. Merge, aprovação de PR, deploy, cluster, nuvem, credenciais, mensagens, conectores e arquivos do bot continuam vindo para você. **Os commits e as PRs saem com a sua conta do GitHub**, e a descrição da PR diz quem pediu. Testes e builds executam código no seu computador, então dê esse acesso só a quem você confia. No modo `perguntar`, toda ação espera por você.

Com `leitura`, os pedidos da pessoa rodam com ferramentas só para consulta, em sessão separada da do dono, sem anexos e sem envio de arquivos. Leituras conhecidas passam sem perguntar. Um comando de shell não reconhecido, que não pareça alteração, é aprovado pela própria pessoa, na thread em que ela pediu. Alterações, edições de arquivo, conectores, credenciais, arquivos privados do bot e o botão de liberar o pedido todo continuam com o dono. Cada concessão, retirada, uso e decisão fica registrada na auditoria. As DMs de terceiros com o bot são espelhadas ao dono. Nas conversas pessoais do dono, a leitura de contexto exige pedido dele e começa com uma janela pequena. A credencial pessoal é usada apenas para leitura. Os dados enviados ao motor podem incluir mensagens do Slack. Confira as políticas do seu time antes de conectar o app.

A Home do proprietário e `cota status` consultam o Codex em segundo plano e mostram a última medição disponível do Claude. O comando funciona sem iniciar uma conversa com IA. A [integração do agente](instalar-slack.md#agente-no-slack) explica as fontes de consumo, a ativação e os atalhos. Use `agente ajuda` na DM para conhecer os comandos.

## Mensagens para outras pessoas

Peça com suas palavras, como "avisa a Ana que o deploy terminou" ou "responde no meu nome nessa thread que eu vejo amanhã". O motor procura a pessoa ou o canal, escreve o texto e pede o envio ao controlador. Ele também edita mensagens já enviadas.

A aprovação mostra o destino, a identidade e o texto completo, de até 2.400 caracteres. As pessoas aparecem marcadas, não pelo ID: quem recebe, quem fez o pedido e quem o texto marca. Se a aprovação chega num canal, o Slack pode notificar quem participa dele. Por padrão a mensagem sai como bot. Ela sai em seu nome só quando você pedir. **Liberar o pedido todo** vale para mensagens do bot. Mensagens em seu nome perguntam sempre, exceto no modo admin, que envia tudo sem perguntar.

O bot também anexa um arquivo à mensagem, como um HTML ou PDF que ele gerou no pedido. A aprovação mostra o nome e o tamanho, e o arquivo passa pelas mesmas conferências dos que saem na resposta. Mensagem com anexo pergunta sempre, mesmo com o pedido todo liberado, e só sai como bot.

As credenciais do Slack ficam no controlador e não chegam ao motor. Textos com formato de credencial conhecido são recusados. Se o Slack não confirmar o envio, o bot avisa e não repete.

## Anexos

Mande arquivos junto do pedido, na DM, no canal de trabalho ou marcando o bot. Ele baixa os anexos da mensagem, de mensagens encaminhadas e da thread para a pasta privada do pedido, e o motor lê dali. Limites por pedido: 10 arquivos, 50 MB cada, 150 MB no total.

Peça um arquivo e o bot publica na thread, junto da resposta. No modo perigoso, gravar com a ferramenta de arquivos nessa pasta de saída não pede aprovação. Arquivos com formato de credencial conhecido ficam retidos, e a resposta avisa. As pastas são apagadas depois de sete dias.

O bot só alcança arquivos de conversas em que ele está. Anexos de pedidos de convidados não são baixados.

## Credenciais para o motor

Quando um serviço pede cookie, token ou chave, grave o arquivo na pasta `credentials` do perfil, com uma pasta por serviço:

```text
credentials/
  grafana/cookies.txt
  vault/token
```

Pronto: não precisa avisar no pedido, na persona nem numa skill. A cada pedido seu, o bot vê os nomes e as datas desses arquivos e usa o do serviço que precisar. Se faltar ou vencer, ele diz qual arquivo colocar e onde. Para trocar, grave por cima. Para tirar o acesso, apague o arquivo.

- O nome da pasta é o do serviço, e o bot é orientado a usar o arquivo só ali.
- O conteúdo não vai para o pedido. O controlador lista só os nomes e fecha a pasta para outros usuários do computador.
- Usar um desses arquivos pergunta antes, mesmo com a conversa liberada. Só o modo `admin` não pergunta.
- Só os seus pedidos recebem a lista. Quem tem `leitura` ou `implementar` não recebe.
- Arquivos vazios, ocultos, `.lock`, atalhos e pastas muito fundas ficam de fora.

Prefira acessos temporários e restritos ao que o pedido precisa. As credenciais do Slack não ficam aqui.

## Painel

`./murilinho monitor` mostra o endereço, que só abre no próprio computador. `túnel abrir`, na DM do bot, leva o painel ao celular com uma senha nova a cada abertura.

![Visão geral do painel, com o que espera por você e o que está rodando](img/visao-geral.png)

- **Conversas:** peça, acompanhe e aprove sem sair do painel. Veja [abaixo](#conversar-pelo-painel).
- **Visão geral:** o que precisa de você, com o caminho para responder, e o que está rodando.
- **Trabalhos:** cada trabalho com as fases, o plano, o que foi conferido e o que foi só declarado.
- **Pedidos** e **Atividade:** o que cada mensagem virou, com cada comando e o resultado.
- **Murilinho Escuta:** atalhos do [app de transcrição](escuta.md) e conferência de arquivos assinados.
- **Métricas:** pedidos, interrupções, tempos, decisões do avaliador, modelos, especialistas e causas de parada.
- **Administração:** acessos delegados, lembretes e acompanhamentos, com criar, mudar e tirar.
- **Ajustes:** pedidos ao mesmo tempo e atualizações.

Dar acesso e criar lembrete pedem uma senha: a que você criou para [conversar pelo painel](#conversar-pelo-painel) ou a que `túnel abrir` envia.

### Conversar pelo painel

A tela **Conversas** faz o mesmo que a DM do bot: recebe pedidos e comandos, mostra o que está acontecendo, guarda o histórico de cada assunto e traz os botões de aprovação. Nada do que se escreve ali vai para o Slack.

![Conversa no painel com um pedido, a resposta do bot e uma aprovação esperando decisão](img/conversa-painel.png)

Antes da primeira vez, crie a senha no terminal do computador onde o bot roda:

```sh
murilinho panel password
```

- A senha protege as conversas e as aprovações. O resto do painel continua aberto no próprio computador.
- O navegador fica conectado por 7 dias. **Sair** encerra antes, e trocar a senha desconecta todos.
- No celular, abra o painel com `túnel abrir`. São duas senhas: a do túnel, nova a cada abertura, e a da conversa.
- **Anexar** envia até 10 arquivos de até 50 MB por mensagem. No computador, também dá para arrastar o arquivo ou colar uma imagem. Os anexos ficam guardados por 7 dias.
- Arquivos que o bot entrega aparecem com **Baixar arquivo**.
- Cada conversa tem contexto próprio. **Nova conversa** abre outra, e a lista troca entre elas. Várias podem trabalhar ao mesmo tempo.
- **Opções** dá nome à conversa, fixa no topo ou arquiva. Uma conversa arquivada volta com uma mensagem nova, e enquanto espera uma aprovação ela continua na lista.
- A busca olha todas as mensagens, os nomes e os anexos, inclusive nas arquivadas.
- **Ligar avisos** mostra uma notificação do navegador quando o bot responde ou precisa de você. Ela traz só o nome da conversa e depende do painel aberto em alguma aba. Não funciona no navegador do celular.
- Num perfil com Slack, alguns recursos continuam só na DM do bot: memórias, perfis, acompanhamentos e os botões de continuação embaixo da resposta.

### Usar sem o Slack

O Slack é opcional. No `setup`, responda `n` a **Conectar ao Slack agora?**, ou rode `murilinho setup panel`. O assistente cria o perfil e pede a senha da conversa. Nenhum token é necessário.

A tela Conversas passa a ser o lugar principal do bot: pedidos, comandos, aprovações, lembretes, memórias, perfis, acompanhamento de PR e botões de continuação funcionam ali.

O que depende do Slack some do painel e do menu de `ajuda`, e fica desligado: ler e enviar mensagens por lá, atender outras pessoas, acompanhar conversas e o canal de trabalho. Se você pedir para avisar alguém, o bot entrega o texto pronto e diz que não enviou.

No celular, envie `túnel abrir` na conversa e rode `murilinho remote access` no terminal para ver o link e a senha. Eles não aparecem na conversa, porque ela fica guardada.

Para conectar o Slack depois, pare o bot com `murilinho drain` e rode `murilinho setup slack`. As conversas, os acessos e os lembretes continuam. Os acompanhamentos de PR ativos terminam e precisam ser criados de novo. Um perfil com Slack não volta a ser só do painel.

## Terminal

Depois de reiniciar o computador, ligue o bot com `~/.murilinho/murilinho start`. Se ele já estiver ligado, nada muda.

O túnel só inicia por comando explícito. Também aceita `tunel` e `tunnel`. A abertura pelo Slack é reservada à DM do dono, sem anexos ou edições. O bot testa a página externa de login antes de entregar o acesso. Se uma das mensagens efêmeras não aparecer, envie `túnel abrir` novamente ou use `./murilinho remote access` no Terminal. O acesso termina quando o controlador para. Uma nova abertura após o fechamento gera outra senha.

```sh
cd ~/.murilinho
./murilinho status
./murilinho monitor
./murilinho audit
./murilinho drain
```

`drain` deixa os trabalhos atuais terminarem antes de sair. Confira `status` até o controlador ficar inativo. Use `start` para voltar. `stop` interrompe o serviço e pode exigir revisão. O painel fica em loopback e permite conferir etapas, aprovações e retomadas. A aprovação válida retoma o pedido elegível. Uma entrega incerta ou etapa pendente de conferência pode exigir revisão. O acesso remoto é opcional e fica desligado por padrão.

### Comandos agendados e manter o computador acordado

Opcional. Crie `~/.murilinho/automation.json`, gravável só por você (`chmod 600`). O controlador lê o arquivo ao iniciar. Use `./murilinho automation` para validar e ver o resumo.

```json
{
  "keep_awake": { "enabled": true },
  "schedules": [
    {
      "name": "renovar-acesso",
      "check": ["minha-ferramenta", "status"],
      "command": ["minha-ferramenta", "login"],
      "every": "6h",
      "run_at_start": true
    }
  ]
}
```

| Campo | Efeito |
| --- | --- |
| `command` | Lista de argumentos, executada sem shell. Prefira o caminho completo do programa. |
| `check` | Opcional. Se terminar com sucesso, o acesso continua válido e `command` não roda. |
| `every` | Intervalo de 1m ou mais, como `20m` ou `6h`. |
| `timeout` | Limite da execução. O padrão é `10m`. |
| `run_at_start` | Executa também quando o controlador inicia. |
| `os` | Restringe a `darwin`, `linux` ou `windows`. |

`keep_awake` impede a suspensão enquanto o controlador estiver ativo. O padrão usa `caffeinate` no macOS, `systemd-inhibit` no Linux e `SetThreadExecutionState` pelo PowerShell no Windows. `display` mantém também a tela ligada. Para outro programa, defina `keep_awake.command` por sistema, com `{pid}` no lugar do processo do controlador, por exemplo `{"linux": ["meu-inibidor", "--pid={pid}"]}`.

O log local registra o nome do agendamento e o resultado, sem argumentos nem saída. Deixe senhas e tokens fora do arquivo. Uma falha de comando não interrompe o controlador.

## Atualizações

Nas versões com atualizador, o binário de release deve ficar em `./murilinho` na pasta privada do perfil (permissões 700), em macOS ou Linux, ARM ou x64. O assistente pergunta se deve instalar automaticamente. Por padrão o bot consulta o GitHub a cada seis horas enquanto estiver ativo e só avisa o dono sobre versões estáveis novas. O link da DM abre as notas da versão.

Use o menu **ajuda** na DM do dono, o painel em **Ajustes → Atualizações** ou o terminal dentro do perfil (por exemplo, `./murilinho update status`). No terminal os comandos são em inglês: `update status|auto|manual`, `update channel beta|stable`, `upgrade` e `rollback`. Os nomes em português continuam aceitos.

| Comando | Efeito |
| --- | --- |
| atualização status | Versão em uso, modo, canal e resultado da última consulta |
| atualizar | Solicita a versão mais recente do canal ao controlador |
| atualização auto | Autoriza as próximas instalações automáticas |
| atualização manual | Apenas avisa |
| atualização canal beta | Inclui prévias RC e estáveis |
| atualização canal estável | Exclui prévias, sem fazer downgrade |
| rollback | Restaura o executável anterior compatível e volta ao modo manual |

O controlador verifica a assinatura Ed25519 do pacote e o formato do perfil, espera os trabalhos ativos e substitui o executável. A fila, a persona, as sessões e a base ficam no perfil. O reinício fecha o túnel e pode interromper o painel brevemente. Se o novo processo falhar ao iniciar, o anterior é restaurado. Se a inicialização ficar incerta, consulte `./murilinho status` e o log local antes de agir. O rollback não restaura o banco. Instalações gerenciadas pelo Homebrew usam `brew upgrade omurilo/tap/murilinho` após drenar e antes de iniciar novamente.

### Primeira atualização a partir da RC.1 ou troca manual

A RC.1 não contém o atualizador. Para atualizar, drene a fila, confira a parada, faça backup privado consistente e substitua somente o executável. Mantenha a pasta do perfil, incluindo o banco SQLite e seus arquivos auxiliares. Preserve também os dados de sessão dos CLIs. **Compartilhe só os ZIPs gerados em dist.** O perfil contém credenciais, histórico e respostas. A pasta de trabalho dos novos perfis é `work/` e o processo roda com a conta local.
