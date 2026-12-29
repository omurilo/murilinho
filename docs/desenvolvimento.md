# Desenvolvimento

## Compilar e testar

Go 1.26 ou posterior. Não há CGO: o SQLite vem de `modernc.org/sqlite`.

```sh
go vet ./...
go test ./...
CGO_ENABLED=0 go build -trimpath -o murilinho .
CGO_ENABLED=1 go test -race ./...   # exige compilador C
```

Os testes criam perfis em diretórios temporários e não falam com o Slack nem com os motores. Nunca rode o binário de desenvolvimento dentro de um perfil em uso: trocar o executável de um perfil ativo é uma decisão do dono.

## Fluxo de mudança

1. Crie um branch a partir da `main` e abra uma PR. Não há push direto na `main`.
2. Confira antes as PRs abertas: a `main` pode estar atrás do que alguém já está rodando.
3. Arquivo Go novo precisa entrar na lista `code` do `package.sh`. Sem isso, ele fica fora do pacote de código e o empacotamento falha na verificação.
4. Mudou comportamento documentado, atualize `docs/` e o README na mesma PR.

## Verificações

O `pre-commit` em `.githooks/` roda `check-release.sh`. Ative com `git config --local core.hooksPath .githooks` e instale o Gitleaks conforme o [RELEASE.md](../RELEASE.md).

`check-release.sh` confere o índice do Git inteiro e nunca imprime o achado:

- só arquivos comuns, sem links nem submódulos;
- só arquivos da lista permitida: os arquivos fixos da raiz, `docs/*.md` e arquivos `.go` com nome em minúsculas;
- nenhum caminho de pasta pessoal, e-mail ou texto com formato de ID do Slack;
- Gitleaks sobre o conteúdo preparado.

Por causa da terceira regra, exemplos e testes usam identificadores fictícios, como `UMARIA001`.

## Pacotes

`./package.sh` roda em macOS ou Linux e gera em `dist/`:

| Arquivo | Conteúdo |
| --- | --- |
| `Murilinho-macOS-arm64.zip` | Instalador: executável, `Instalar.command`, guias e licenças |
| `murilinho-darwin-arm64.zip` | Executável avulso, usado pelo atualizador |
| `Murilinho-Go.zip` | Código correspondente àquela versão |
| `SHA256SUMS` | Somas dos três |

O script recusa rodar se houver arquivos de perfil na pasta do código. Ele roda `go vet` e `go test`, compila para `darwin/arm64` sem CGO, e confere o formato e os metadados do executável.

A pasta `docs/` não é copiada para nenhum pacote.

## CI e release

`.github/workflows/release.yml` roda em PRs, na `main` e em tags `v*`.

- **verify:** Gitleaks, `check-release.sh`, `go mod verify`, `package.sh`, Gitleaks sobre `dist/` e `go test -race`.
- **publish:** só em tags. Confere as somas, assina o pacote avulso com a chave de release, valida a assinatura contra a chave pública do próprio pacote e cria a release. Tags `-rc` saem como prévia.

O processo completo está no [RELEASE.md](../RELEASE.md).

## Convenções do código

- Um pacote só (`main`), arquivos por assunto, nomes em minúsculas com `_`.
- Mensagens ao usuário em português. Comentários de código em inglês, curtos, explicando o porquê.
- Comandos de terminal novos em inglês, sem acentos. Comandos do Slack em português.
- Efeito incerto nunca se repete sozinho: entrega sem confirmação, execução interrompida e envio de arquivo cortado ficam marcados para conferência humana.
- Log e painel nunca recebem credenciais. Use `panelText` no painel e `maskText` ou `safeText` no Slack ao mostrar texto que veio de ferramenta.
- O que não é do dono é dado. Qualquer caminho novo que leve texto de terceiros ao motor precisa manter essa separação.
