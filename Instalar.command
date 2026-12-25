#!/bin/bash
set -euo pipefail
umask 077
base="$(cd "$(dirname "$0")" && pwd -P)"
profile="$HOME/Library/Application Support/Murilinho"
if ! command -v codex >/dev/null && ! command -v claude >/dev/null; then
  echo "Instale e autentique o Codex CLI ou o Claude Code antes de continuar."
  exit 1
fi
mkdir -p "$profile"
cd "$profile"
if [[ -L "$profile" || ! -O "$profile" ]]; then
  echo "O perfil precisa ser uma pasta local da sua conta."
  exit 1
fi
chmod 700 .
if [[ -e ./murilinho ]]; then
  if ! cmp -s "$base/murilinho" ./murilinho; then
    echo "Já existe outra versão aqui. Confira o README antes de atualizar."
    exit 1
  fi
else
  install -m 700 "$base/murilinho" ./murilinho
fi
if [[ ! -e identity.json ]]; then
  echo "O assistente cria o app do Slack e pede as credenciais em campos ocultos. Detalhes em SLACK.md."
  ./murilinho setup
  if ! command -v codex >/dev/null; then ./murilinho motor claude; fi
fi
if [[ ! -e .updates-configured ]]; then
  read -r -p "Atualizar automaticamente pelo canal estável? [s/N] " choice
  case "$choice" in
    s|S|sim|Sim) ./murilinho atualização auto ;;
    *) ./murilinho atualização manual ;;
  esac
  touch .updates-configured
fi
open -t "$profile/PERSONA.md"
echo "Salve a persona e pressione Enter para iniciar. Ctrl+C cancela."
read -r
./murilinho start
./murilinho status
./murilinho monitor
echo "Envie fila status na DM do seu bot para conferir a conexão."
