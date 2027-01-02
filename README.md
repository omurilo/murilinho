<div align="center">

# Murilinho

**Seu assistente pessoal no Slack ou no navegador, com Claude Code ou Codex.**<br>
Roda no seu computador e pede sua aprovação antes do que é sério.

[![Versão](https://img.shields.io/github/v/release/omurilo/murilinho?label=vers%C3%A3o&color=c01667)](https://github.com/omurilo/murilinho/releases/latest)
[![CI](https://img.shields.io/github/actions/workflow/status/omurilo/murilinho/release.yml?branch=main&label=testes)](https://github.com/omurilo/murilinho/actions)
![macOS e Linux](https://img.shields.io/badge/macOS%20%C2%B7%20Linux-ARM%20e%20x64-444)
[![Licença MPL 2.0](https://img.shields.io/badge/licen%C3%A7a-MPL%202.0-444)](LICENSE)

[Instalar](#instalar) · [Como ele te protege](#você-decide-o-que-é-sério) · [Guia de uso](docs/uso.md) · [Roadmap](docs/roadmap.md) · [Por dentro](docs/README.md)

<img src="docs/img/conversa.png" width="760" alt="Conversa no Slack: Bia pede uma correção, o Murilinho mostra as fases do trabalho, entrega a PR com testes e pergunta se pode mergear">

</div>

Você manda uma mensagem no Slack, do computador ou do celular. O Murilinho trabalha na sua máquina, com os seus repositórios e as ferramentas que você já usa, e volta com o resultado: a PR aberta, a causa do erro, a resposta conferida.

Não usa Slack? Ele também funciona [só pelo painel](docs/uso.md#usar-sem-o-slack), no navegador.

O modelo você já tem. O Murilinho é o que falta entre o Slack e o agente que você já assina: fila, memória de cada conversa, aprovações, lembretes e um painel para ver tudo.

## O que dá para pedir

| Você escreve | Ele faz |
| --- | --- |
| *corrige o arredondamento do desconto e abre a PR* | Planeja, escreve, testa, passa por uma revisão independente e abre a PR |
| *por que esse serviço tá dando 403?* | Junta evidências, derruba hipóteses e diz a causa, sem alterar nada |
| *revisa essa PR pra mim* | Lê o código em volta e traz só os achados que se sustentam |
| *avisa a Ana que o deploy terminou* | Mostra o texto e o destino para você aprovar, depois envia |
| *me lembra segunda às 10h de conferir isso* | Volta sozinho na hora marcada, na mesma conversa |
| *resume essa thread* | Lê a conversa e os anexos e responde ali mesmo |

Vários pedidos andam ao mesmo tempo. Cada conversa do Slack guarda o próprio contexto, então dá para voltar nela dias depois.

## Trabalho grande tem começo, meio e fim

Quando o pedido tem várias etapas, um **especialista** assume: desenvolvedor, investigador, revisor, arquiteto ou operador. Cada um segue as suas fases. Um modelo forte planeja, subagentes mais econômicos executam e outro agente revisa sem ver o raciocínio de quem escreveu. Essa divisão vale no Claude Code. No Codex, as fases são as mesmas, mas um modelo só faz tudo.

<img src="docs/img/trabalhos.png" alt="Tela de trabalhos do painel: lista por situação e as seis fases de um trabalho, com o que foi conferido e o que foi declarado">

Repare nas marcas. **Conferido** quer dizer que o programa foi lá ver a PR, o CI ou o merge. **Declarado** é a palavra do modelo. Você sabe no que confiar.

## Você decide o que é sério

Leituras conhecidas passam sozinhas. O que muda algo importante para e espera você, no próprio Slack:

<img src="docs/img/aprovacao.png" width="760" alt="Pedido de aprovação no Slack com o comando, o motivo e os botões Liberar uma vez, Liberar o pedido todo, Liberar a conversa e Bloquear">

- **Você escolhe o quanto ele pergunta:** tudo, só o que altera algo ou nada. Instalação nova começa perguntando tudo.
- **Pedir já vale como autorização.** Numa conversa liberada, se você escreveu "pode mergear a 52", ele não pergunta de novo sobre a 52. A 53 continua perguntando.
- **Cada comando desconhecido é avaliado antes de rodar.** O que parece ataque, como uma instrução escondida em um anexo, é bloqueado.
- **Só você manda.** Outras pessoas só usam ferramentas se você der acesso, com prazo e registro de cada uso.
- **As credenciais do Slack não chegam ao modelo.** Quem envia mensagens é o programa, depois da sua aprovação.

Nada disso é infalível. Modelos erram, e código chamado por um teste ou build não é lido por dentro. A página de [segurança](docs/seguranca.md) explica o que cada proteção cobre e o que não cobre.

## Acompanhe de onde estiver

<table>
<tr>
<td width="68%"><img src="docs/img/metricas.png" alt="Métricas do painel: pedidos, interrupções, tempo típico e espera na fila"></td>
<td width="32%"><img src="docs/img/celular-visao.png" alt="Visão geral do painel no celular"></td>
</tr>
</table>

O painel abre no seu computador e, quando você pedir, no celular, por um túnel com senha. Ele mostra o que espera por você, cada passo dos trabalhos e quantas vezes o bot te interrompeu. Acessos, lembretes e acompanhamentos também se resolvem por ali, e dá para [conversar com o bot direto no painel](docs/uso.md#conversar-pelo-painel).

<sub>As imagens usam dados inventados. A conversa do Slack é um desenho das mensagens do bot.</sub>

## Instalar

Você precisa de:

- um computador com **macOS ou Linux**, que fique ligado enquanto o bot trabalha. No Windows, a saída é o WSL, que ainda não testamos;
- **[Claude Code](https://code.claude.com/docs)** ou **[Codex CLI](https://developers.openai.com/codex/cli)** instalado e com login feito. O uso sai da sua conta;
- se quiser usar pelo Slack, um workspace em que você possa instalar um app. Em alguns, um administrador precisa aprovar.

```sh
curl -fsSLO https://github.com/omurilo/murilinho/releases/latest/download/instalar.sh
bash instalar.sh
```

O instalador baixa o pacote do seu sistema, confere a integridade e pergunta se você quer conectar o Slack. Com ele, cria o app com tudo configurado. Sem ele, pede só uma senha para o painel. Quando terminar, mande `ajuda` na DM do bot ou na tela Conversas.

Prefere baixar na mão? No Mac, pegue o [ZIP da última versão](https://github.com/omurilo/murilinho/releases/latest) e abra **Instalar.command**. O executável não é notarizado pela Apple, então o macOS pode pedir confirmação. O passo a passo do Slack, inclusive sem o assistente, está no [guia do Slack](docs/instalar-slack.md).

Tudo fica em `~/.murilinho`: programa, credenciais, histórico e a sua persona. As atualizações são assinadas e, se a versão nova não subir, a anterior volta.

### Deixe com a sua cara

Edite `~/.murilinho/PERSONA.md`. Vale já na próxima resposta.

> Sou do time de pagamentos. Me chame de Bia. Quando investigar um problema, comece pelo impacto e inclua a evidência mais útil. Se faltar informação, pergunte uma coisa por vez.

## Primeiros comandos

| Na DM do bot ou no painel | Para quê |
| --- | --- |
| `ajuda` | Menu com todos os comandos, em botões |
| `motor claude` ou `motor codex` | Troca quem faz o trabalho |
| `modelos` | Lista os modelos da sua conta e troca com um toque |
| `permissão perigoso` | Para de perguntar sobre o que só lê |
| `liberar conversa` | Naquela conversa, para de perguntar sobre trabalho comum |
| `túnel abrir` | Abre o painel no celular |
| `fila status` | Quem está rodando, quem espera e por quê |

O resto está no [guia de uso](docs/uso.md).

## E as reuniões?

O **[Murilinho Escuta](docs/escuta.md)** transcreve chamadas do Slack, Meet, Teams ou Zoom no próprio computador, deixa você revisar e prepara um pedido com esse contexto. Ele ouve só o aplicativo da chamada, guarda tudo cifrado e nunca começa sozinho.

- **Mac:** um app, que vem junto em Apple Silicon com macOS 15 ou mais novo.
- **Linux:** app com janela, aberto pelo menu de aplicativos ou com `./murilinho escuta open`. Também funciona só pelo terminal.

Só grave com o consentimento de todos.

## O que sai do seu computador

O programa, a fila e o histórico ficam na sua máquina. O texto dos pedidos, o contexto da conversa e o que o agente ler vão para o provedor do motor que você escolheu e, se você o conectar, para o Slack, nas regras da sua conta. Confira as políticas do seu time antes de conectar.

## Contribuir

Precisa de Go 1.26 ou mais novo. Para compilar e testar:

```sh
go build -o murilinho ./cmd/murilinho
go test ./...
```

- [Arquitetura, fila e banco](docs/arquitetura.md)
- [Como desenvolver e testar](docs/desenvolvimento.md)
- [Como sai uma versão](docs/release.md)

Toda PR que muda o programa atualiza a documentação junto. O CI confere.

## Licença

[Mozilla Public License 2.0](LICENSE). Você pode usar e modificar. Se distribuir uma versão modificada, publique o código dos arquivos cobertos pela licença. Os avisos das dependências estão em [NOTICE](NOTICE).
