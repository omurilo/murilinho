# Publicar o Murilinho

O diretório que contém este documento é a raiz do repositório. Mantenha um repositório privado da equipe, separado dos perfis pessoais. Nunca inicialize Git na pasta de um bot em funcionamento.

## Antes do primeiro push

1. Instale Go com CGO, ferramentas de linha de comando do Xcode e Gitleaks. Uma opção é `go install github.com/zricethezav/gitleaks/v8@v8.24.3`. Inclua a pasta de binários Go no PATH.
2. Ative o hook em cada clone com `git config --local core.hooksPath .githooks`. Após preparar mudanças com git add, rode `./check-release.sh`. O hook verifica os arquivos do índice, incluindo arquivos adicionados à força. Não imprime o conteúdo dos achados.
3. Confira a identidade do autor em Git, revise o diff e a lista de arquivos e rode `./package.sh` no Mac Apple Silicon. Execute `gitleaks git --redact` antes de enviar o histórico. Não use o perfil da aplicação como diretório de desenvolvimento.
4. No GitHub, proteja a branch main e as tags v*, restrinja a criação de tags aos mantenedores e exija revisão das alterações dos workflows. Ative a proteção de push contra segredos se disponível. O CI é uma verificação adicional após o push. Se um segredo for exposto, revogue-o e acione o processo de incidentes da equipe.

## Versões

O workflow verifica pull requests e pushes para main. Uma tag `v1.0.0-rc.1` cria uma prévia. Uma tag `v1.0.0` cria uma versão estável. Use uma tag nova em um commit revisado e já integrado à main. Após aprovação da publicação, envie apenas essa tag. Confira a execução em Actions e os downloads na aba Releases.

O build roda em [macOS arm64](https://docs.github.com/en/actions/reference/runners/github-hosted-runners) com permissão de leitura, sem credenciais do Slack ou dos motores. Apenas o job de publicação recebe escrita em contents. Ele baixa os artefatos da mesma execução, confere a integridade e usa [gh release create](https://cli.github.com/manual/gh_release_create) com verificação da tag. Não usa token pessoal.

| Arquivo | Uso |
| --- | --- |
| Murilinho-macOS-arm64.zip | Primeira instalação com assistente, manifesto e documentação |
| murilinho-darwin-arm64.zip | Executável avulso para atualizar uma instalação |
| Murilinho-Go.zip | Código selecionado, testes e arquivos de build |
| SHA256SUMS | Conferência de integridade dos três ZIPs |

Baixe os quatro arquivos na mesma pasta e execute `shasum -a 256 -c SHA256SUMS`. Os pacotes não têm notarização Apple. O instalador usa um script .command e um executável local. Para atualizar, siga o README e preserve o perfil.

O GitHub também gera arquivos do código da tag. O histórico e toda a árvore versionada precisam estar livres de dados pessoais. Ao adicionar arquivos, atualize a lista de empacotamento em package.sh, a validação em check-release.sh e o .gitignore.

## Licenciamento

Mantenha LICENSE e NOTICE nos três pacotes. Ao distribuir o instalador ou o executável, disponibilize também o Murilinho-Go.zip da mesma compilação e garanta que os destinatários possam acessá-lo. Revise os avisos de terceiros ao mudar as dependências.
