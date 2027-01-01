#!/bin/bash
set -euo pipefail
umask 077
cd "$(dirname "$0")"
asr="${TINYASR_DIR:?Informe o caminho do código do TinyASR em TINYASR_DIR}"
out="$PWD/.build"
app="$out/Murilinho Escuta.app"
res="$app/Contents/Resources"
mkdir -p "$res" "$app/Contents/MacOS"
cargo build --offline --manifest-path "$asr/Cargo.toml" --release --features c-api
for m in en-es-it-pt.tzf silero_vad.onnx; do
  gzip -dc "$asr/models/$m.gz" > "$res/$m"
done
cp "$asr/LICENSE" "$res/TinyASR-LICENSE"
cp Info.plist "$app/Contents/"
flags=(-swift-version 5 -target arm64-apple-macosx15.0 -O -import-objc-header "$asr/include/tinyasr.h" "$asr/target/release/libtinyasr.a" Archive.swift Recognition.swift Audio.swift)
swiftc "${flags[@]}" Escuta.swift -o "$app/Contents/MacOS/Escuta"
codesign --force --sign "${ESCUTA_SIGN_ID:--}" "$app"
codesign --verify --strict "$app"
if [[ "${1:-}" == test ]]; then
  swiftc "${flags[@]}" Tests.swift -o "$out/tests"
  say -v Luciana -o "$out/test.aiff" "O projeto foi aprovado. A próxima reunião será na segunda-feira às dez horas da manhã."
  "$out/tests" "$res" "$out/test.aiff"
fi
echo "$app"
