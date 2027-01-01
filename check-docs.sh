#!/bin/bash
# Uma PR que muda o programa muda também a documentação, ou diz por que não.
# Uso: PR_BODY="texto da PR" ./check-docs.sh BASE
set -euo pipefail
base="${1:?informe o commit de base}"
changed="$(git diff --name-only "$base"...HEAD)"
code="$(grep -Ev '_test\.go$' <<<"$changed" | grep -E '\.go$|^escuta/|^(monitor\.html|escuta\.html|especialistas\.md|schema\.sql|instalar\.sh|Instalar\.command|slack-manifest\.json|PERSONA\.example\.md)$' || true)"
docs="$(grep -E '^docs/|^(README|SLACK|RELEASE)\.md$' <<<"$changed" || true)"
if [[ -z "$code" ]]; then echo "A PR não muda o programa."; exit 0; fi
if [[ -n "$docs" ]]; then echo "Documentação na PR:"; echo "$docs"; exit 0; fi
# O motivo precisa vir na mesma linha.
if grep -Eiq '^[[:space:]*_>-]*documentação:[*_[:space:]]*não muda[^[:alnum:]]+[[:alnum:]].{9,}' <<<"${PR_BODY:-}"; then
  echo "A PR explica por que a documentação não muda."; exit 0
fi
cat >&2 <<'T'
Esta PR muda o programa e não muda a documentação. Faça uma das duas coisas:
- atualize o README ou docs/, com prints novos se a tela mudou; ou
- escreva no texto da PR: "Documentação: não muda. MOTIVO".
T
exit 1
