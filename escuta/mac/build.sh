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
flags=(-swift-version 5 -target arm64-apple-macosx15.0 -O -import-objc-header "$asr/include/tinyasr.h" "$asr/target/release/libtinyasr.a" Archive.swift Seal.swift Drive.swift Recognition.swift Audio.swift)
swiftc "${flags[@]}" Escuta.swift -o "$app/Contents/MacOS/Escuta"
codesign --force --sign "${ESCUTA_SIGN_ID:--}" "$app"
codesign --verify --strict "$app"
if [[ "${1:-}" == test ]]; then
  swiftc "${flags[@]}" Tests.swift -o "$out/tests"
  say -v Luciana -o "$out/test.aiff" "O projeto foi aprovado. A próxima reunião será na segunda-feira às dez horas da manhã."
  samples="$(mktemp -d "$out/synthetic.XXXXXXXX")"
  "$out/tests" "$res" "$out/test.aiff" "$samples"
  if command -v node >/dev/null && [[ -f ../../internal/app/web/monitor.html ]]; then
    node - "$samples" <<'JS'
const fs=require('node:fs'),assert=require('node:assert/strict')
const src=fs.readFileSync('../../internal/app/web/monitor.html','utf8')
const verify=new Function(src.slice(src.indexOf('async function verifyEscuta'),src.indexOf('let escutaCheck'))+';return verifyEscuta')()
const [txt,pub,pack]=['txt','pub','mespack'].map(ext=>new Blob([fs.readFileSync(process.argv[2]+'/synthetic.'+ext)]))
async function check(){
  assert.match(await verify(txt,pub,pack),/Cópia cifrada conferida/)
  await assert.rejects(verify(new Blob([txt,'x']),pub,pack),/inválida/)
  await assert.rejects(verify(txt,pub,new Blob([pack,'x'])),/não corresponde/)
  console.log('OK · verificador do painel')
}
check().catch(error=>{console.error(error);process.exitCode=1})
JS
  fi
fi
echo "$app"
