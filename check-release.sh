#!/bin/bash
# Check the index, including previously tracked files. Never print a finding.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
export PATH="$PWD/.git/bin:$PATH"
command -v gitleaks >/dev/null || { echo "Instale Gitleaks conforme RELEASE.md."; exit 1; }
tmp="$(mktemp -d)"
trap 'rm -rf -- "$tmp"' EXIT
git ls-files --stage -z > "$tmp/index"
while IFS= read -r -d '' entry; do
  path="${entry#*$'\t'}"
  case "${entry%% *}" in 100644|100755) ;; *) echo "Link ou submódulo bloqueado."; exit 1 ;; esac
  case "$path" in
    .github/workflows/release.yml|.githooks/pre-commit|.gitignore|LICENSE|NOTICE|README.md|RELEASE.md|SLACK.md|PERSONA.example.md|especialistas.md|slack-manifest.json|Instalar.command|instalar.sh|check-docs.sh|.github/workflows/docs.yml|package.sh|check-release.sh|schema.sql|go.mod|go.sum|monitor.html|escuta.html) ;;
    escuta/Drive.swift|escuta/Seal.swift|escuta/Audio.swift|escuta/Archive.swift|escuta/Escuta.swift|escuta/Recognition.swift|escuta/Tests.swift|escuta/build.sh|escuta/Info.plist) ;;
    escuta/linux/Cargo.toml|escuta/linux/Cargo.lock|escuta/linux/build.sh|escuta/linux/janela.c|escuta/linux/src/main.rs) ;;
    *) [[ "$path" =~ ^[a-z][a-z0-9_]*\.go$ && "$path" != migration_test.go || "$path" =~ ^docs/[A-Za-z][A-Za-z0-9_-]*\.md$ || "$path" =~ ^docs/img/([a-z][a-z0-9-]*\.png|slack\.html|prints\.js)$ ]] || { echo "Arquivo fora da lista permitida no índice."; exit 1; } ;;
  esac
done < "$tmp/index"
mkdir "$tmp/source"
git checkout-index --all --prefix="$tmp/source/"
# Imagens não passam pela busca de texto. Elas só podem sair do perfil de demonstração.
if find "$tmp/source/docs/img" -name '*.png' -size +400k 2>/dev/null | grep -q .; then
  echo "Imagem grande demais em docs/img."
  exit 1
fi
if grep -rEqI '(/[U]sers/[^/]+/|[[:alnum:]._%+-]+@[[:alnum:]-]+(\.[[:alnum:]-]+)*\.[[:alpha:]]{2,}|(^|[^A-Z0-9])[UD][0-9][A-Z0-9]{9,11}([^A-Z0-9]|$))' "$tmp/source"; then
  echo "Possível identificação pessoal. Revise os arquivos preparados."
  exit 1
fi
gitleaks dir --redact --no-banner --max-decode-depth 2 "$tmp/source"
echo "Índice verificado."
