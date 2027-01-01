# Publicar o Murilinho

O diretório que contém este documento é a raiz do repositório. Mantenha um repositório privado da equipe, separado dos perfis pessoais. Nunca inicialize Git na pasta de um bot em funcionamento.

## Antes do primeiro push

1. Instale Go 1.26 ou posterior, zip, unzip, file, shasum e Gitleaks. Uma opção é `go install github.com/zricethezav/gitleaks/v8@v8.24.3`. Inclua a pasta de binários Go no PATH.
2. Ative o hook em cada clone com `git config --local core.hooksPath .githooks`. Após preparar mudanças com git add, rode `scripts/check-release.sh`. O hook verifica os arquivos do índice, incluindo arquivos adicionados à força. Não imprime o conteúdo dos achados.
3. Confira a identidade do autor em Git, revise o diff e a lista de arquivos e rode `scripts/package.sh` no Linux ou macOS. Execute `gitleaks git --redact` antes de enviar o histórico. Não use o perfil da aplicação como diretório de desenvolvimento.
4. No GitHub, proteja a branch main e as tags v*, restrinja a criação de tags aos mantenedores e exija revisão das alterações dos workflows. Ative a proteção de push contra segredos se disponível. O CI é uma verificação adicional após o push. Se um segredo for exposto, revogue-o e acione o processo de incidentes da equipe.

## Versões

O workflow verifica pull requests e pushes para main. Uma tag `v1.0.0-rc.1` cria uma prévia. Uma tag `v1.0.0` cria uma versão estável. Use uma tag nova em um commit revisado e já integrado à main. Após aprovação da publicação, envie apenas essa tag. Confira a execução em Actions e os downloads na aba Releases.

O build roda no Ubuntu 24.04 com permissão de leitura, sem credenciais do Slack ou dos motores. Apenas o job de publicação recebe escrita em contents. Ele baixa os artefatos da mesma execução, confere a integridade e usa [gh release create](https://cli.github.com/manual/gh_release_create) com verificação da tag. Não usa token pessoal.

| Arquivo | Uso |
| --- | --- |
| instalar.sh | Instala no Mac e no Linux. Baixa o pacote do sistema e confere a soma |
| Murilinho-macOS-arm64.zip e Murilinho-macOS-Intel.zip | Instalação com dois cliques no Mac |
| Murilinho-Instalador-SISTEMA-ARQUITETURA.tar.gz | Pacote que o instalar.sh baixa, para darwin e linux, em arm64 e amd64 |
| murilinho-SISTEMA-ARQUITETURA.zip | Executável avulso para atualizar uma instalação |
| murilinho-SISTEMA-ARQUITETURA.zip.sig | Assinatura Ed25519 do pacote avulso, vinculada à tag e ao nome do arquivo |
| murilinho-escuta-linux-ARQUITETURA.zip e .sig | Transcritor e janela do Escuta para Linux. O `escuta install` baixa e confere. Ao trocar o transcritor, a janela ou os modelos, aumente `listenerVersion` em `internal/escuta/listener.go` para quem já instalou receber |
| Murilinho-Go.zip | Código selecionado, testes e arquivos de build |
| SHA256SUMS | Conferência de integridade de todos os arquivos acima, menos as assinaturas |

Para conferir, baixe os arquivos e SHA256SUMS na mesma pasta e execute `shasum -a 256 --ignore-missing -c SHA256SUMS`. A assinatura de atualização requer o secret de Actions MURILINHO_RELEASE_KEY (Ed25519 em PEM). O job de publicação confere a assinatura contra a chave pública distribuída em internal/release/key.go antes de publicar. Nunca inclua material privado no repositório ou nos ZIPs. A mensagem assinada contém a tag, o nome do ZIP avulso e seu SHA-256 hexadecimal em minúsculas, cada um seguido de LF. Uma rotação exige uma versão de transição confiável antes da troca. Se perder a chave, distribua uma nova base confiável manualmente. Forks precisam configurar sua própria chave, os endereços do repositório e a distribuição inicial.

O binário inclui a tag via GITHUB_REF_NAME. Para testar o empacotamento local use RELEASE_VERSION com uma tag de teste em um perfil isolado. Builds dev não executam o atualizador. Incremente profileFormat antes de mudanças incompatíveis no banco ou no perfil para exigir migração manual.

Os pacotes não têm notarização Apple. O instalador usa um script .command e um executável local. Para atualizar, siga o README e preserve o perfil.

O GitHub também gera arquivos do código da tag. O histórico e toda a árvore versionada precisam estar livres de dados pessoais. Um tipo novo de arquivo ou uma pasta nova precisa entrar na validação de `scripts/check-release.sh` e no `.gitignore`. O pacote de fontes leva tudo que está no Git.

## Licenciamento

Mantenha LICENSE e NOTICE em todos os pacotes. Ao distribuir o instalador ou o executável, disponibilize também o Murilinho-Go.zip da mesma compilação e garanta que os destinatários possam acessá-lo. Revise os avisos de terceiros ao mudar as dependências.

## Validação do build sem CGO

O script usa `CGO_ENABLED=0` para os testes normais e a compilação. No Ubuntu ele compila para macOS e Linux, em arm64 e amd64, verifica o formato de cada executável e confere a plataforma e a ausência de CGO nos metadados do executável. O pacote traz as licenças do módulo SQLite fixado no go.mod. A etapa separada de `go test -race` exige CGO e um compilador C no Linux. Os binários distribuídos são os da etapa anterior.

O script executa o comando de ajuda do binário que corresponde ao sistema do build. Antes de uma versão estável, rode o instalador no Mac e em um Linux limpo.

## Escuta no pacote oficial

O build inclui o ZIP do Escuta no executável assinado do controlador. O pacote para instalação e o de atualização entregam o mesmo app. Os limites de 48 MiB para o ZIP de atualização e 96 MiB para o executável garantem compatibilidade com clientes anteriores.

O `scripts/package.sh` baixa o app revisado da v1.2.0 e valida seu SHA-256 antes de compilar. Para usar uma cópia local idêntica, defina `ESCUTA_ZIP` com o caminho absoluto. Ao mudar o app ou modelos, revise e publique primeiro o novo artefato do Escuta e atualize a URL e a soma esperada no script. O instalador preserva cópias existentes, inclusive as manuais. Execute o teste em um Mac sem instalação global e com HOME temporário para conferir a extração e a assinatura. A compilação Go de desenvolvimento não instala apps.
