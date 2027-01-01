#!/bin/bash
# Compila o transcritor e a janela do Escuta para Linux e monta o pacote com os
# modelos. A janela usa o GTK e o WebKit do sistema, por isso é compilada na
# própria arquitetura.
# Uso: build.sh SAIDA.zip [amd64|arm64]
set -euo pipefail
umask 022
out="$(cd "$(dirname "${1:?informe o arquivo de saída}")" && pwd -P)/$(basename "$1")"
case "${2:-$(uname -m)}" in
  amd64|x86_64) target=x86_64-unknown-linux-musl ;;
  arm64|aarch64) target=aarch64-unknown-linux-musl ;;
  *) echo "Arquitetura sem suporte." >&2; exit 1 ;;
esac
cd "$(dirname "$0")"
# Revisão conferida do TinyASR. Ao trocar, revise o código, as licenças e as somas.
revision=82df8aaa266baacd80f54f80459028dd24e55b31
if [[ ! -d tinyasr/.git ]]; then
  git clone -q --filter=blob:none --no-checkout https://github.com/dkaraush/tinyasr.git tinyasr
  git -C tinyasr sparse-checkout set --no-cone /Cargo.toml /LICENSE /include/ /src/ /models/en-es-it-pt.tzf.gz /models/silero_vad.onnx.gz
fi
git -C tinyasr checkout -q "$revision"
[[ "$(git -C tinyasr rev-parse HEAD)" == "$revision" ]]
cargo build --locked --release --target "$target"
stage="$(mktemp -d)"
trap 'rm -rf -- "$stage"' EXIT
install -m 755 "target/$target/release/escuta-asr" "$stage/"
for name in en-es-it-pt.tzf silero_vad.onnx; do gzip -dc "tinyasr/models/$name.gz" > "$stage/$name"; done
cp tinyasr/LICENSE "$stage/TinyASR-LICENSE"
# shellcheck disable=SC2046
cc -O2 -Wall -Wextra -Werror -D_FORTIFY_SOURCE=2 -fstack-protector-strong -fPIE -pie -Wl,-z,relro,-z,now -s -o "$stage/escuta-janela" janela.c $(pkg-config --cflags --libs gtk+-3.0 webkit2gtk-4.1 gio-unix-2.0)
file "$stage/escuta-asr" | grep -q 'static'
rm -f "$out"
(cd "$stage" && zip -Xq "$out" escuta-asr escuta-janela en-es-it-pt.tzf silero_vad.onnx TinyASR-LICENSE)
echo "$out"
