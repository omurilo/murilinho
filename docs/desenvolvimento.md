# Desenvolvimento

## Antes de implementar

Descreva como a pessoa vai usar a mudança pelo Slack no celular, inclusive se o controlador ficar indisponível. Antes de depender de um sistema operacional, arquitetura ou interface gráfica, consulte os [critérios de portabilidade do roadmap](roadmap.md#antes-de-escolher-a-plataforma). Na PR, registre as plataformas verificadas, limitações e alternativas. Para uma janela local, avalie Wails primeiro.

## Compilar e testar

Go 1.26 ou posterior. Não há CGO: o SQLite vem de `modernc.org/sqlite`.

```sh
go vet ./...
go test ./...
CGO_ENABLED=0 go build -trimpath -o murilinho ./cmd/murilinho
CGO_ENABLED=1 go test -race ./...   # exige compilador C
```

Os testes criam perfis em diretórios temporários e não falam com o Slack nem com os motores. Nunca rode o binário de desenvolvimento dentro de um perfil em uso: trocar o executável de um perfil ativo é uma decisão do dono.

## Fluxo de mudança

1. Crie um branch a partir da `main` e abra uma PR. Não há push direto na `main`.
2. Confira antes as PRs abertas: a `main` pode estar atrás do que alguém já está rodando.
3. Cada arquivo tem a sua pasta, e a raiz fica só com o README, as licenças e o módulo Go. Um tipo novo de arquivo precisa ser liberado no `.gitignore` e em `scripts/check-release.sh`.
4. **Toda PR que muda o programa muda a documentação junto.** O CI confere com `scripts/check-docs.sh`. Se nada visível mudou, escreva no texto da PR `Documentação: não muda.` e o motivo, na mesma linha.
5. Mudou uma tela, refaça as imagens.

## Imagens da documentação

Elas saem de um perfil inventado (`demo_test.go`) e de um desenho das mensagens do Slack (`docs/img/slack.html`). Nunca use um perfil de verdade: a imagem não passa pela busca de dados pessoais.

```sh
MURILINHO_DEMO=8790 go test -run TestDemoPanel -timeout 1h ./internal/app   # deixe rodando
npm install --no-save playwright-core                          # em outra pasta
PLAYWRIGHT=/caminho/node_modules/playwright-core node docs/img/prints.js "$PWD/docs/img"
```

O script usa o Google Chrome instalado. Reduza as cores antes de commitar: cada imagem pode ter até 400 KB.

## Verificações

O `pre-commit` em `.githooks/` roda `scripts/check-release.sh`. Ative com `git config --local core.hooksPath .githooks` e instale o Gitleaks conforme o [guia de versões](release.md).

`check-release.sh` confere o índice do Git inteiro e nunca imprime o achado:

- só arquivos comuns, sem links nem submódulos;
- só arquivos da lista permitida: os arquivos fixos da raiz, código em `cmd/` e `internal/`, e os tipos esperados em cada uma das outras pastas;
- nenhum caminho de pasta pessoal, e-mail ou texto com formato de ID do Slack;
- Gitleaks sobre o conteúdo preparado.

Por causa da terceira regra, exemplos e testes usam identificadores fictícios, como `UMARIA001`.

Senhas e tokens de teste também são inventados, com valores óbvios, como `senha-de-teste`. Se o campo precisa ter nome de credencial, como `approval_password`, termine a linha com `// ggignore`, a marca do GitGuardian para valor fictício. Nunca use a marca em código de produção nem para esconder um valor real.

## Pacotes

`scripts/package.sh` roda em macOS ou Linux e gera em `dist/`:

| Arquivo | Conteúdo |
| --- | --- |
| `Murilinho-macOS-arm64.zip`, `Murilinho-macOS-Intel.zip` | Instalador para abrir com dois cliques no Mac |
| `Murilinho-Instalador-SISTEMA-ARQUITETURA.tar.gz` | O mesmo conteúdo, para o `instalar.sh` baixar. `darwin` e `linux`, em `arm64` e `amd64` |
| `murilinho-SISTEMA-ARQUITETURA.zip` | Executável avulso, usado pelo atualizador |
| `murilinho-escuta-linux-ARQUITETURA.zip` | Transcritor e janela do Escuta para Linux, compilados pelo CI em `escuta/linux` |
| `instalar.sh` | Instalador dos dois sistemas. Sozinho, baixa o pacote certo |
| `Murilinho-Go.zip` | Código correspondente àquela versão |
| `SHA256SUMS` | Soma de cada arquivo |

O script recusa rodar se houver arquivos de perfil na pasta do código. Ele roda `go vet` e `go test`, compila para os quatro alvos sem CGO, e confere o formato e os metadados de cada executável. O Escuta só entra no do Mac com Apple Silicon.

As imagens da janela do Escuta vêm de `MURILINHO_DEMO_ESCUTA=1 go test -v -run TestDemoWindow -timeout 1h ./internal/escuta`, com sessões inventadas.

O pacote de código (`Murilinho-Go.zip`) leva tudo que está no Git.

## CI e release

`.github/workflows/docs.yml` confere se a PR traz a documentação. `.github/workflows/release.yml` roda em PRs, na `main` e em tags `v*`.

- **verify:** Gitleaks, `check-release.sh`, `go mod verify`, `package.sh`, Gitleaks sobre `dist/` e `go test -race`.
- **escuta-linux:** compila o transcritor e a janela em máquinas x64 e ARM e confere que os dois abrem.
- **publish:** só em tags. Confere as somas, assina cada pacote avulso com a chave de release, valida as assinaturas contra a chave pública do próprio pacote e cria a release. Tags `-rc` saem como prévia.

O processo completo está no [guia de versões](release.md).

## Convenções do código

- Um pacote só (`main`), arquivos por assunto, nomes em minúsculas com `_`.
- Mensagens ao usuário em português. Comentários de código em inglês, curtos, explicando o porquê.
- Comandos de terminal novos em inglês, sem acentos. Comandos do Slack em português.
- Efeito incerto nunca se repete sozinho: entrega sem confirmação, execução interrompida e envio de arquivo cortado ficam marcados para conferência humana.
- Log e painel nunca recebem credenciais. Use `activity.Text` no painel e `rules.MaskText` ou `base.SafeText` no Slack ao mostrar texto que veio de ferramenta.
- O que não é do dono é dado. Qualquer caminho novo que leve texto de terceiros ao motor precisa manter essa separação.
