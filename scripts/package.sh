#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
export COPYFILE_DISABLE=1
export CGO_ENABLED=0
host="$(go env GOHOSTOS)/$(go env GOHOSTARCH)"
export GOOS="${host%/*}" GOARCH="${host#*/}"
for entry in identity.json engine.sqlite3 bot_token token app_token events.log; do
  [[ ! -e "$entry" ]] || { echo "Perfil detectado na pasta de código. Distribuição interrompida."; exit 1; }
done
# Pin the reviewed, standalone macOS build. An offline build may supply the same ZIP.
escuta_zip="${ESCUTA_ZIP:-}"
if [[ -n "$escuta_zip" && "$escuta_zip" != /* ]]; then escuta_zip="$PWD/$escuta_zip"; fi
mkdir -p dist
stage="$(mktemp -d "$PWD/dist/build.XXXXXXXX")"
kit=Murilinho-Instalador
src=Murilinho-Go
mkdir "$stage/$kit" "$stage/$src"
# O pacote para instalar leva só o que a pessoa usa.
cp LICENSE NOTICE README.md install/Instalar.command install/instalar.sh internal/app/assets/slack-manifest.json "$stage/$kit/"
mkdir "$stage/$kit/docs"
cp docs/*.md "$stage/$kit/docs/"
[[ -x "$stage/$kit/Instalar.command" && -x "$stage/$kit/instalar.sh" ]] || exit 1
# O pacote de código leva tudo que está no Git. Fora de um clone, a pasta já é
# o pacote de código.
if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  git ls-files -z > "$stage/files"
else
  find . -type f -not -path './dist/*' -print0 > "$stage/files"
fi
while IFS= read -r -d '' name; do
  [[ -f "$name" && ! -L "$name" ]] || { echo "Arquivo ausente ou link: $name"; exit 1; }
  mkdir -p "$stage/$src/$(dirname "$name")"
  cp "$name" "$stage/$src/$name"
done < "$stage/files"
rm "$stage/files"
cd "$stage/$src"
sqlite_dir="$(go list -m -f '{{.Dir}}' modernc.org/sqlite)"
[[ -n "$sqlite_dir" ]]
for license in LICENSE LICENSE-SQLITE LICENSE-3RD-PARTY.md; do
  printf '\nmodernc.org/sqlite · %s\n\n' "$license" >> NOTICE
  cat "$sqlite_dir/$license" >> NOTICE
done
cp NOTICE "$stage/$kit/NOTICE"
if [[ -n "$escuta_zip" ]]; then
  cp "$escuta_zip" escuta-payload.zip
else
  curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 --max-time 180 \
    https://github.com/omurilo/murilinho/releases/download/v1.2.0/Murilinho-Escuta-macOS-arm64.zip -o escuta-payload.zip
fi
echo "1ac0afb21695b13132bba9fcf793812326ad7d138842fdace7ea90d3b673e62c  escuta-payload.zip" | shasum -a 256 -c -
# O nome do arquivo limita o Escuta ao Mac com Apple Silicon.
mv escuta-payload.zip internal/app/
cat > internal/app/escuta_payload_darwin_arm64.go <<'GO'
package app

import _ "embed"

//go:embed escuta-payload.zip
var packagedEscuta []byte

func init() { escutaBundle = packagedEscuta }
GO
go vet ./...
go test ./...
version="${RELEASE_VERSION:-dev}"
if [[ "${GITHUB_REF_TYPE:-}" == tag ]]; then version="$GITHUB_REF_NAME"; fi
[[ "$version" == dev || "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || exit 1
platforms=(darwin/arm64 darwin/amd64 linux/amd64 linux/arm64)
for platform in "${platforms[@]}"; do
  os="${platform%/*}" arch="${platform#*/}"
  out="$stage/bin/$os-$arch"
  mkdir -p "$out"
  GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false -ldflags="-s -w -X murilinho/internal/app.buildVersion=$version" -o "$out/murilinho" ./cmd/murilinho
  go version -m "$out/murilinho" > "$out/info"
  for setting in CGO_ENABLED=0 "GOOS=$os" "GOARCH=$arch"; do
    grep -Eq "build[[:space:]]+$setting$" "$out/info"
  done
  case "$platform" in
    darwin/arm64) kind='Mach-O.*arm64' ;;
    darwin/amd64) kind='Mach-O.*x86_64' ;;
    linux/amd64) kind='ELF.*x86-64' ;;
    linux/arm64) kind='ELF.*aarch64' ;;
  esac
  file "$out/murilinho" | grep -E "$kind"
done
# Generated inputs are only for the binary. The source archive stays rebuildable.
mkdir "$stage/.inputs"
mv internal/app/escuta_payload_darwin_arm64.go internal/app/escuta-payload.zip "$stage/.inputs/"
cd "$stage"
bash -n "$kit/Instalar.command"
bash -n "$kit/instalar.sh"
# O tar do Mac grava atributos que o do Linux estranha.
tar_flags=(--format=ustar)
if tar --version | grep -q bsdtar; then tar_flags+=(--no-xattrs --no-mac-metadata); fi
for platform in "${platforms[@]}"; do
  name="${platform%/*}-${platform#*/}"
  install -m 700 "bin/$name/murilinho" "$kit/murilinho"
  zip -Xqj "murilinho-$name.zip" "$kit/murilinho" "$kit/LICENSE" "$kit/NOTICE"
  tar "${tar_flags[@]}" -czf "Murilinho-Instalador-$name.tar.gz" "$kit"
  # Older controllers accept up to 48 MiB compressed and 96 MiB extracted.
  [[ $(wc -c < "murilinho-$name.zip") -le 50331648 && $(wc -c < "$kit/murilinho") -le 100663296 ]]
  # O duplo clique no Mac pede um ZIP.
  case "$platform" in
    darwin/arm64) zip -Xqr Murilinho-macOS-arm64.zip "$kit" ;;
    darwin/amd64) zip -Xqr Murilinho-macOS-Intel.zip "$kit" ;;
  esac
done
zip -Xqr Murilinho-Go.zip "$src"
cp "$src/install/instalar.sh" instalar.sh
shasum -a 256 *.zip *.tar.gz instalar.sh > SHA256SUMS
shasum -a 256 -c SHA256SUMS
host_name="${host%/*}-${host#*/}"
if [[ -e "murilinho-$host_name.zip" ]]; then
  mkdir verify
  unzip -q "murilinho-$host_name.zip" -d verify
  tar -xzf "Murilinho-Instalador-$host_name.tar.gz" -C verify
  cmp verify/murilinho "verify/$kit/murilinho"
  test -x "verify/$kit/instalar.sh"
  verify/murilinho --help >/dev/null
fi
for z in *.zip; do unzip -tq "$z"; done
mv ./*.zip ./*.tar.gz instalar.sh SHA256SUMS ../
echo "Pacotes prontos em dist."
