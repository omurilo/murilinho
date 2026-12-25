#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
umask 077
export COPYFILE_DISABLE=1
[[ "$(go env GOOS)/$(go env GOARCH)" == darwin/arm64 ]] || { echo "Compile no macOS arm64"; exit 1; }
for entry in identity.json engine.sqlite3 bot_token token app_token events.log; do
  [[ ! -e "$entry" ]] || { echo "Perfil detectado na pasta de código. Distribuição interrompida."; exit 1; }
done
mkdir -p dist
stage="$(mktemp -d "$PWD/dist/build.XXXXXXXX")"
kit=Murilinho-Instalador
src=Murilinho-Go
mkdir "$stage/$kit" "$stage/$src"
files=(LICENSE NOTICE README.md SLACK.md slack-manifest.yaml Instalar.command)
[[ -x Instalar.command ]] || exit 1
code=(adopt.go adopt_test.go approval.go native.go native_slack.go native_test.go cli.go commands.go consumer.go consumer_test.go daemon_test.go delivery.go delivery_test.go event.go integration_test.go menu.go menu_test.go main.go observe.go panel.go panel_review.go panel_test.go provider.go provider_claude.go provider_codex.go provider_isolation_test.go provider_quota.go quota_status.go provider_test.go queue.go queue_test.go remote.go report.go runtime.go scheduler.go scheduler_test.go service.go slack.go slack_context.go slack_test.go thread_delivery_test.go tunnel.go tunnel_test.go watcher.go watcher_mirror.go watcher_poll.go watcher_socket.go watcher_test.go worker.go)
for name in "${files[@]}" "${code[@]}" go.mod go.sum schema.sql monitor.html PERSONA.example.md .gitignore package.sh RELEASE.md check-release.sh; do
  [[ -f "$name" && ! -L "$name" ]] || exit 1
  cp "$name" "$stage/$src/"
done
mkdir -p "$stage/$src/.github/workflows" "$stage/$src/.githooks"
cp .github/workflows/release.yml "$stage/$src/.github/workflows/"
cp .githooks/pre-commit "$stage/$src/.githooks/"
cp "${files[@]}" "$stage/$kit/"
cd "$stage/$src"
go vet ./...
go test -race ./...
go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$stage/$kit/murilinho" .
cd "$stage"
"$kit/murilinho" --help >/dev/null
bash -n "$kit/Instalar.command"
zip -Xqr Murilinho-macOS-arm64.zip "$kit"
zip -Xqr Murilinho-Go.zip "$src"
zip -Xqj murilinho-darwin-arm64.zip "$kit/murilinho" "$kit/LICENSE" "$kit/NOTICE"
shasum -a 256 *.zip > SHA256SUMS
shasum -a 256 -c SHA256SUMS
mkdir verify
unzip -q murilinho-darwin-arm64.zip -d verify
unzip -q Murilinho-macOS-arm64.zip -d verify
cmp verify/murilinho "verify/$kit/murilinho"
test -x "verify/$kit/Instalar.command"
verify/murilinho --help >/dev/null
for z in *.zip; do
  unzip -tq "$z"
  mv "$z" ../
done
mv SHA256SUMS ../
echo "Pacotes prontos em dist."
