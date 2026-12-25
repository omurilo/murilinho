# Murilinho · assistente pessoal no Slack

Cada pessoa usa seu próprio app Slack, login de IA e perfil local. Para mudar o jeito de responder, edite **PERSONA.md**. A próxima execução lê o arquivo novamente.

## Primeira instalação no Mac com Apple Silicon

1. Instale e autentique o Codex CLI ou o Claude Code. Confira se o comando `codex` ou `claude` funciona no Terminal. Com os dois disponíveis, a instalação escolhe Codex.
2. Crie um app para a sua conta com o [guia do Slack](SLACK.md) e o [manifesto](slack-manifest.yaml). A instalação pode depender de aprovação do workspace.
3. Descompacte o pacote, abra **Instalar.command** e conecte o Slack nos campos ocultos. O executável local não é notarizado. Se o macOS bloquear o programa, use o processo de distribuição aprovado pela sua equipe.
4. O editor vai abrir **PERSONA.md**. Salve, volte ao Terminal e pressione Enter. Na DM do bot, envie `fila status` e depois uma pergunta curta.

O instalador pode ser aberto novamente para editar a persona e iniciar a mesma versão. O computador precisa estar ligado e conectado. Para iniciar após reiniciar o Mac, abra o instalador novamente ou use `./murilinho start` no perfil.

## Sua persona

Um exemplo para substituir o conteúdo do arquivo inteiro

> Sou do time de pagamentos. Chame-me de Bia. Responda em português. Quando investigar um problema, comece pelo impacto e inclua a evidência mais útil. Se faltar informação, faça uma pergunta por vez. Em revisão de código, cite arquivo e linha.

Deixe fora do arquivo senhas, tokens e informações privadas de outras pessoas. A persona orienta o texto e o contexto de trabalho. As permissões continuam sujeitas ao controlador e ao provedor.

## Conversas e trabalho paralelo

| Mensagem na DM | Efeito |
| --- | --- |
| `ajuda`, `help` ou `comandos` | Abre o menu de comandos por categoria, sem chamar a IA. |
| `fila status` | Mostra a fila local sem chamar IA. |
| `cota status` | Na DM do dono, mostra o saldo e a renovação das janelas informadas pelo motor ativo. |
| `economia status` | Mostra o consumo de tokens registrado localmente. |
| `túnel abrir` | Liga o acesso remoto e envia link e senha apenas ao dono em mensagem efêmera. |
| `túnel status` | Consulta o processo sem abrir um túnel nem enviar a senha. |
| `túnel fechar` | Encerra o acesso remoto e mantém o painel local. |
| `motor claude` ou `motor codex` | Seleciona o motor dos próximos pedidos. Cada motor tem sua sessão por thread. |
| `modelo status` | Consulta o modelo Codex da thread. |
| `paralelo 4` | Ajusta o limite global entre 1 e 8. O padrão é 3. |
| `em paralelo, analisa o resumo de vendas` | Inicia uma consulta independente. Termos de dependência como “acima” mantêm a ordem. |
| `em paralelo, consulta a fila do Murilinho` | Consulta as contagens locais em segundo plano. |

Um complemento da mesma pessoa e motor pode entrar no turno ativo nos primeiros 30 segundos. Os demais pedidos comuns aguardam a vez. Consultas independentes explícitas na DM podem terminar antes da tarefa principal. Usam somente o contexto fornecido, sem ferramentas, e não gravam na sessão principal. Se o provedor não confirmar o isolamento, a consulta vai para revisão.

O bot pode responder a terceiros em mensagens diretas ou menções. Essas consultas ficam isoladas, sem ferramentas. As DMs de terceiros com o bot são espelhadas ao dono. Nas conversas pessoais do dono, a leitura de contexto exige pedido dele e começa com uma janela pequena. A credencial pessoal é usada apenas para leitura. Os dados enviados ao motor podem incluir mensagens do Slack. Confira as políticas do seu time antes de conectar o app.

O comando `cota status` consulta o Codex em segundo plano, sem abrir uma conversa ou ocupar uma vaga de execução. O saldo vem dos percentuais do provedor. Se a integração não informar o limite, o bot avisa que o saldo está indisponível. No Claude Code, use `/usage` para conferir o plano.

## Operar no Terminal

O túnel só inicia por comando explícito. Também aceita `tunel` e `tunnel`. A abertura pelo Slack é reservada à DM do dono, sem anexos ou edições. O bot testa a página externa de login antes de entregar o acesso. Se a mensagem efêmera não aparecer, envie `túnel abrir` novamente ou use `./murilinho remoto acesso` no Terminal. O acesso termina quando o controlador para. Uma nova abertura após o fechamento gera outra senha.

```sh
cd "$HOME/Library/Application Support/Murilinho"
./murilinho status
./murilinho monitor
./murilinho audit
./murilinho drain
```

`drain` deixa os trabalhos atuais terminarem antes de sair. Confira `status` até o controlador ficar inativo. Use `start` para voltar. `stop` interrompe o serviço e pode exigir revisão. O painel fica em loopback e permite conferir etapas, aprovações e retomadas. A aprovação válida retoma o pedido elegível. Uma entrega incerta ou etapa pendente de conferência pode exigir revisão. O acesso remoto é opcional e fica desligado por padrão.

Para atualizar, drene a fila, confira a parada, faça backup privado consistente e substitua somente o executável. Mantenha a pasta do perfil, incluindo o banco SQLite e seus arquivos auxiliares. Preserve também os dados de sessão dos CLIs. **Compartilhe só os ZIPs gerados em dist.** O perfil contém credenciais, histórico e respostas. A pasta de trabalho dos novos perfis é `work/` e o processo roda com a conta local.

## Compilar a partir do código

Use Go 1.23 ou posterior com CGO, compilador C e dependências do módulo. No macOS arm64, `./package.sh` compila o código selecionado, testa com o detector de corridas e cria três ZIPs em `dist/`. Os testes usam SQLite temporário, transporte simulado e uma porta local. Para compilar apenas o executável, use `go build -trimpath -o murilinho .`. Para configurar manualmente, siga o guia do Slack em uma pasta de perfil separada.

## Releases

O [guia de publicação](RELEASE.md) descreve os controles de segurança, os pacotes e o processo de release. No Git, a persona distribuída fica em `PERSONA.example.md`. Edite sua persona pessoal somente na pasta do perfil.

## Licença

O código do Murilinho está sob a [Mozilla Public License 2.0](LICENSE). Quando distribuir uma versão modificada, disponibilize o código dos arquivos cobertos pela MPL-2.0 sob a mesma licença. Arquivos novos e independentes podem usar outras licenças. Consulte os [avisos das dependências](NOTICE).

O arquivo `Murilinho-Go.zip` de cada release contém o código correspondente ao instalador e ao executável daquela versão.
