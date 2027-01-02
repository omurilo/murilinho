#!/bin/bash
# Instala o Murilinho no Mac e no Linux. Funciona de dois jeitos: dentro do
# pacote, com o executável ao lado, ou sozinho, baixando a versão do sistema.
set -euo pipefail
umask 077
repo="https://github.com/omurilo/murilinho/releases"
fail() { echo "$1" >&2; exit 1; }

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) fail "Este instalador atende macOS e Linux. No Windows, use o WSL." ;;
esac
case "$(uname -m)" in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64) arch=amd64 ;;
  *) fail "Não há pacote para $(uname -m). Veja no README como compilar." ;;
esac
# Um Terminal em Rosetta diz x86_64 em um Mac com Apple Silicon.
if [[ "$os" == darwin && "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" == 1 ]]; then arch=arm64; fi

base="$(cd "$(dirname "${BASH_SOURCE[0]:-.}")" && pwd -P)"
profile="$HOME/.murilinho"
# As primeiras versões usavam outra pasta. Um perfil que já existe continua lá.
old="$HOME/Library/Application Support/Murilinho"
if [[ -e "$old/identity.json" && ! -e "$profile/identity.json" ]]; then profile="$old"; fi

if ! command -v codex >/dev/null && ! command -v claude >/dev/null; then
  fail "Instale e autentique o Claude Code ou o Codex CLI antes de continuar."
fi

if [[ ! -x "$base/murilinho" || ! -f "$base/slack-manifest.json" ]]; then
  for tool in curl tar; do command -v "$tool" >/dev/null || fail "Falta o programa $tool."; done
  tmp="$(mktemp -d)"
  trap 'rm -rf -- "$tmp"' EXIT
  version="${MURILINHO_VERSION:-}"
  from="$repo/latest/download"
  if [[ -n "$version" ]]; then from="$repo/download/$version"; fi
  kit="Murilinho-Instalador-$os-$arch.tar.gz"
  echo "Baixando ${version:-a versão mais nova} para $os/$arch."
  for name in "$kit" SHA256SUMS; do
    curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 "$from/$name" -o "$tmp/$name" || fail "Não consegui baixar $name."
  done
  (
    cd "$tmp"
    grep -F "  $kit" SHA256SUMS > wanted
    if command -v sha256sum >/dev/null; then sha256sum -c wanted; else shasum -a 256 -c wanted; fi
  ) >/dev/null || fail "O pacote baixado não confere. Nada foi instalado."
  tar -xzf "$tmp/$kit" -C "$tmp"
  base="$tmp/Murilinho-Instalador"
fi

mkdir -p "$profile"
if [[ -L "$profile" || ! -O "$profile" ]]; then fail "O perfil precisa ser uma pasta local da sua conta."; fi
cd "$profile"
chmod 700 .
unset MURILINHO_HOME
if [[ -e ./murilinho ]]; then
  cmp -s "$base/murilinho" ./murilinho || fail "Já existe outra versão em $profile. Para trocar, use ./murilinho upgrade nessa pasta."
else
  install -m 700 "$base/murilinho" ./murilinho
fi
if [[ "$os/$arch" == darwin/arm64 ]]; then
  if ./murilinho escuta install; then
    echo "Murilinho Escuta disponível em Aplicativos. Abra o app para ativar os atalhos."
  else
    echo "O bot pode continuar. Para tentar instalar o Escuta depois, use ./murilinho escuta install."
  fi
fi
if [[ "$os" == linux && ! -x "${XDG_DATA_HOME:-$HOME/.local/share}/murilinho-escuta/motor/escuta-asr" ]]; then
  read -r -p "Quer transcrever chamadas neste computador? Baixa perto de 35 MB. [s/N] " choice || true
  case "$choice" in
    s|S|sim|Sim) ./murilinho escuta install || echo "O bot pode continuar. Para tentar de novo, use ./murilinho escuta install." ;;
    *) echo "Se mudar de ideia, use ./murilinho escuta install nesta pasta." ;;
  esac
fi
if [[ ! -e identity.json ]]; then
  echo "O assistente pergunta se você quer usar o Slack ou só o painel no navegador. Com o Slack, ele cria o app e pede as credenciais em campos ocultos."
  ./murilinho setup
  if ! command -v codex >/dev/null; then ./murilinho engine claude; fi
fi
if [[ ! -e .updates-configured ]]; then
  read -r -p "Atualizar automaticamente pelo canal estável? [s/N] " choice
  case "$choice" in
    s|S|sim|Sim) ./murilinho update auto ;;
    *) ./murilinho update manual ;;
  esac
  touch .updates-configured
fi
echo "Perfil em $profile"
if [[ "$os" == darwin ]]; then
  open -t "$profile/PERSONA.md"
  read -r -p "Salve a persona e pressione Enter para iniciar. Ctrl+C cancela. "
else
  echo "Edite PERSONA.md nessa pasta quando quiser mudar o jeito de responder."
fi
./murilinho start
./murilinho status
./murilinho monitor
if [[ -e bot_token ]]; then
  echo "Envie fila status na DM do seu bot para conferir a conexão."
else
  echo "Abra o endereço acima e entre em Conversas com a senha que você criou."
fi
