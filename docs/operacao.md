# Operação

## Pasta do perfil

O padrão é `~/.murilinho`. O programa usa a primeira opção que encontrar (`home.go`):

1. `MURILINHO_HOME`, com caminho completo;
2. a pasta atual, se já for um perfil;
3. a pasta do executável, se já for um perfil;
4. `~/.murilinho`;
5. `~/Library/Application Support/Murilinho`, das primeiras versões, só se `~/.murilinho` ainda não tiver um perfil.

Só o `setup` cria a pasta, com permissão 700. `murilinho home` mostra qual está em uso. Perfis antigos não são movidos: as sessões do Claude Code são ligadas ao caminho da pasta e não seriam retomadas em outro lugar.

A pasta é privada, separada do código, e nunca deve ser compartilhada.

| Arquivo | Conteúdo |
| --- | --- |
| `murilinho` | Executável em uso |
| `murilinho.previous` | Executável anterior, para rollback |
| `identity.json` | Dono, bot, DM do bot, workspace e app |
| `engine.sqlite3` | Fila, sessões, etapas, autorizações e configuração |
| `PERSONA.md` | Estilo de resposta, lido a cada execução |
| `automation.json` | Opcional: comandos agendados e manter acordado |
| `bot_token`, `token`, `app_token` | Credenciais do Slack |
| `credentials/<serviço>/` | Acessos que o motor pode usar nos seus pedidos, como cookies do Grafana ou um token temporário do Vault. Veja [Credenciais para o motor](uso.md#credenciais-para-o-motor) |
| `backups/banco/` | Cópias diárias do banco |
| `events.log` | Eventos recebidos |
| `go-engine.log` | Saída do controlador |
| `go-engine.pid`, `consumer.lock`, `update.lock`, `watcher.lock` | PID e bloqueios |
| `supervision.disabled` | Criado por `stop` e `drain`; impede o `supervise` de religar |
| `remote.enabled` | Habilita o acesso remoto |
| `all_state.json`, `mirror_threads.json`, `last_ts`, `bot_last_ts` | Cursores do watcher |
| `STATUS.md` | Relatório gerado por `report` e `supervise` |
| `work/` | Diretório de trabalho dos motores, com `files/<pedido>/entrada` e `saida` |

## Comandos de terminal

Rode de qualquer pasta. `murilinho help` mostra a lista.

| Comando | Efeito |
| --- | --- |
| `version` | Versão e formato do perfil |
| `home` | Pasta do perfil em uso |
| `setup [panel\|slack]` | Cria o perfil, só com o painel ou com o Slack. Sem argumento, pergunta |
| `start`, `serve`, `supervise` | Inicia em segundo plano, neste terminal, ou confere e religa |
| `drain`, `stop` | Encerra depois dos trabalhos atuais, ou interrompe |
| `status`, `audit` | Fila e consistência do histórico |
| `report`, `live` | Gera `STATUS.md` ou acompanha no terminal |
| `monitor` | Endereço do painel |
| `panel password` | Cria ou troca a senha para conversar pelo painel |
| `engine codex\|claude\|status` | Motor dos próximos pedidos |
| `permission ask\|dangerous\|admin\|status` | Modo de aprovação |
| `approval-ttl status\|90\|1h30m` | Prazo das aprovações de ferramenta |
| `gate status\|on\|off` | Análise de comandos no modo perigoso |
| `sites status\|liberar SITE\|tirar SITE` | Sites que o motor abre sem perguntar |
| `backup`, `backup status` | Copia o banco agora, ou mostra a última cópia |
| `backup dir PASTA\|padrão`, `backup keep DIAS` | Pasta das cópias e dias de histórico |
| `model list\|status\|default\|NOME` | Modelo dos próximos pedidos no motor atual |
| `parallel N` | Limite de tarefas |
| `quota`, `economy` | Cotas e uso |
| `remote status\|start\|stop\|access` | Acesso remoto |
| `automation` | Valida `automation.json` |
| `update status\|auto\|manual`, `update channel beta\|stable` | Modo e canal de atualização |
| `upgrade`, `rollback` | Agenda a troca de versão ou a volta à anterior |
| `app status\|update` | Escopos do app do Slack |

Os comandos de terminal são em inglês. Os nomes antigos em português (`motor`, `permissao`, `remoto`, `atualização`, `atualizar`) continuam aceitos, para não quebrar scripts existentes. Os comandos enviados pelo Slack seguem em português.

Para manutenção sem cortar trabalho: `drain`, esperar `status` mostrar o controlador inativo, e `start`. `stop` interrompe as execuções, que voltam como pedidos em revisão.

## Backup e histórico

Uma vez por dia o controlador copia o banco, confere a cópia e guarda as 7 mais recentes em `backups/banco`. Depois de uma cópia boa, apaga a entrada e a saída das ferramentas com mais de 30 dias e as linhas de progresso com mais de 90, só de pedidos encerrados. Pedidos, respostas, etapas e auditoria ficam.

A pasta padrão está no mesmo disco e não protege contra a perda dele. Use `backup dir` para apontar outro disco. A cópia tem o conteúdo das conversas: a pasta precisa ser privada.

Para restaurar: `stop`, guarde o `engine.sqlite3` atual e os arquivos `-wal` e `-shm` em outra pasta, copie o backup para `engine.sqlite3` e use `start`. O que aconteceu depois da cópia não volta, e o cursor de leitura volta junto: confira `fila status` antes de mandar pedidos.

Cópias `antes-esquema-N` são feitas antes de cada migração e não são apagadas.

## Painel

Local, em `http://127.0.0.1:8765` por padrão (a porta fica em `config`). Mostra a fila, as execuções, a capacidade, as atualizações e a atividade recente. A tela **Atividade** lista mensagens, ferramentas e aprovações de todos os atendimentos, com filtros, busca por texto, comando ou `#pedido` e histórico completo em **Carregar mais antigas**. Clicar em uma linha abre a entrada, a saída, a pasta, a duração e a execução; o número leva ao pedido.

No detalhe de um pedido ficam as etapas, as autorizações, o diagnóstico e o formulário de revisão.

Ações de revisão: retomar, conferir, salvar, concluir, validar a leitura do contexto e registrar a resolução. Se a mesma causa de falha se repete depois de uma retomada, a próxima fica bloqueada até alguém registrar o que mudou.

## Acesso remoto

Exige o arquivo `remote.enabled`. `remote start`, ou `túnel abrir` na DM, sobe uma porta local protegida por senha e a expõe por um túnel rápido da Cloudflare, usando `cloudflared` se estiver instalado.

- A senha é aleatória, gerada a cada início e mantida só em memória.
- Pelo Slack, link e senha saem em duas mensagens efêmeras, só para o dono, na DM do bot. No terminal, `remote access`.
- O acesso só é dado como pronto depois de a página de login responder pelo túnel.
- Sessões duram 12 horas. Tentativas erradas são limitadas por minuto.
- O túnel fecha quando o controlador para.

## Comandos agendados e manter acordado

`automation.json` é opcional e lido no início do controlador. Formato e campos estão no [guia de uso](uso.md#comandos-agendados-e-manter-o-computador-acordado).

- Cada agendamento roda em sua própria rotina, sem sobreposição consigo mesmo. A primeira execução acontece depois de `every`, ou no início com `run_at_start`.
- Com `check`, o comando só roda se a verificação falhar. Serve para renovar um acesso apenas quando ele caiu.
- Os comandos herdam o ambiente do controlador e rodam na pasta pessoal do usuário. Se o controlador for iniciado fora de um terminal, o `PATH` pode ser mínimo: prefira caminhos completos.
- O resultado vai para `go-engine.log`, só com o nome e o desfecho.
- `keep_awake` sobe um processo auxiliar preso ao PID do controlador: `caffeinate` no macOS, `systemd-inhibit` no Linux e uma chamada de `SetThreadExecutionState` pelo PowerShell no Windows. Se o auxiliar cair, o controlador tenta de novo a cada minuto.

Há pacotes para macOS e Linux, em ARM e x64. Em Windows o código ainda não compila, porque outras partes usam chamadas próprias de Unix.

## Atualizações

Só valem para a instalação local padrão: macOS ou Linux, em ARM ou x64, executável em `./murilinho` dentro do perfil com permissão 700, e versão de release. Instalações pelo Homebrew recebem a orientação de usar o `brew upgrade`.

- Modos: `manual` (padrão) e `auto`. Canais: `estável` e `beta`, que inclui as prévias `-rc`. A consulta ao GitHub acontece a cada 6 horas.
- Cada sistema tem o seu pacote, `murilinho-SISTEMA-ARQUITETURA.zip`. O nome faz parte do texto assinado, então um não passa pelo outro.
- Se a versão nova não ficar de pé, a anterior volta e a atualização automática pausa. Depois de resolver, `murilinho update auto` religa.
- O pacote é verificado por assinatura Ed25519 sobre a tag, o nome do arquivo e o SHA-256. A chave pública está em `internal/release/key.go`.
- Com pedidos em execução, a versão nova assume a fila na hora e a antiga termina só o que já estava fazendo. `status` mostra as duas, e `stop` para ambas. Se uma das versões não suportar essa passagem, a troca espera os trabalhos ativos. O túnel cai na troca.
- Se a subida falhar, o anterior volta e o modo passa para `manual`.
- `rollback` restaura `murilinho.previous` e também passa para `manual`. O banco não é restaurado; uma versão antiga demais para o esquema atual se recusa a iniciar.

## Não inicia: "execução anterior não confirmada como encerrada"

O serviço não começa enquanto uma execução do motor da vez anterior ainda roda, para não atender o mesmo pedido duas vezes. Cada execução deixa um marcador `engine.child*.pid`. Os que sobraram de execuções encerradas são limpos no início, mesmo que o número do processo já pertença a outro programa. Se a mensagem aparecer, ela diz qual processo ainda está vivo: espere ele terminar ou encerre-o.
