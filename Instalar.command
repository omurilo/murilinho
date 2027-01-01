#!/bin/bash
set -euo pipefail
umask 077
base="$(cd "$(dirname "$0")" && pwd -P)"
profile="$HOME/.murilinho"
old="$HOME/Library/Application Support/Murilinho"
# As primeiras versões usavam outra pasta. Um perfil que já existe continua lá.
if [[ -e "$old/identity.json" && ! -e "$profile/identity.json" ]]; then profile="$old"; fi
if ! command -v codex >/dev/null && ! command -v claude >/dev/null; then
  echo "Instale e autentique o Codex CLI ou o Claude Code antes de continuar."
  exit 1
fi
mkdir -p "$profile"
if [[ -L "$profile" || ! -O "$profile" ]]; then
  echo "O perfil precisa ser uma pasta local da sua conta."
  exit 1
fi
cd "$profile"
chmod 700 .
unset MURILINHO_HOME
if [[ -e ./murilinho ]]; then
  if ! cmp -s "$base/murilinho" ./murilinho; then
    echo "Já existe outra versão aqui. Confira o README antes de atualizar."
    exit 1
  fi
else
  install -m 700 "$base/murilinho" ./murilinho
fi
if ./murilinho escuta install; then
  echo "Murilinho Escuta disponível em Aplicativos. Abra o app para ativar os atalhos."
else
  echo "O bot pode continuar. Para tentar instalar o Escuta depois, use ./murilinho escuta install."
fi
if [[ ! -e identity.json ]]; then
  echo "O assistente cria o app do Slack e pede as credenciais em campos ocultos. Detalhes em SLACK.md."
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
open -t "$profile/PERSONA.md"
echo "Salve a persona e pressione Enter para iniciar. Ctrl+C cancela."
read -r
./murilinho start
./murilinho status
./murilinho monitor
echo "Envie fila status na DM do seu bot para conferir a conexão."
