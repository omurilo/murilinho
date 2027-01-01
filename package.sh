#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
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
files=(LICENSE NOTICE README.md SLACK.md slack-manifest.json Instalar.command instalar.sh)
[[ -x Instalar.command && -x instalar.sh ]] || exit 1
code=(escuta_store.go escuta_record.go escuta_cli.go escuta_terminal_test.go escuta_drive.go escuta_window.go escuta_window_test.go demo_test.go escuta_install.go escuta_install_test.go escuta.go escuta_test.go panel_work.go panel_metrics.go panel_admin.go panel_admin_test.go specialist.go specialist_work.go specialist_run.go specialist_test.go click.go click_test.go owner_dm_test.go conversation_watch.go conversation_watch_test.go read_rules.go read_rules_test.go line.go line_test.go upkeep.go upkeep_test.go sites.go sites_test.go routine.go routine_test.go engine_path.go policy.go policy_test.go attempt.go outcome.go reminder.go reminder_test.go release_asked.go release_asked_test.go parallel_auto.go parallel_auto_test.go progress_labels.go agent_insights.go agent_actions.go agent_commands.go agent_home.go agent_progress.go agent_watch.go agent_test.go claude_usage.go claude_direct.go claude_direct_test.go activity.go activity_test.go timelimit.go timelimit_test.go release_effect.go release_effect_test.go release_own.go release_own_test.go release_reach.go release_reach_test.go narrate.go narrate_test.go missed_test.go handover.go handover_test.go release_talk.go release_talk_test.go models.go models_test.go home.go home_test.go gate.go gate_test.go renew.go renew_test.go access.go access_test.go access_build.go access_build_test.go automation.go automation_test.go release.go release_key.go upgrade.go updates.go updates_test.go adopt.go adopt_test.go approval.go native.go native_slack.go native_test.go permission.go permission_test.go notice.go notice_test.go message.go message_test.go work.go work_test.go slack_app.go slack_app_test.go files.go files_test.go cli.go cli_test.go commands.go parallel.go parallel_test.go consumer.go consumer_test.go daemon_test.go delivery.go delivery_test.go event.go integration_test.go menu.go menu_test.go main.go observe.go panel.go panel_review.go panel_test.go provider.go provider_claude.go provider_codex.go provider_codex_agents.go provider_codex_agents_test.go provider_isolation_test.go provider_quota.go quota_status.go provider_test.go queue.go queue_test.go remote.go report.go runtime.go scheduler.go scheduler_test.go service.go store_test.go slack.go slack_context.go slack_test.go thread_delivery_test.go tunnel.go tunnel_test.go watcher.go watcher_mirror.go watcher_poll.go watcher_socket.go watcher_test.go worker.go)
for name in "${files[@]}" "${code[@]}" go.mod go.sum schema.sql monitor.html escuta.html PERSONA.example.md especialistas.md .gitignore package.sh RELEASE.md check-release.sh check-docs.sh; do
  [[ -f "$name" && ! -L "$name" ]] || exit 1
  cp "$name" "$stage/$src/"
done
mkdir -p "$stage/$src/escuta/linux/src" "$stage/$src/docs"
for name in escuta/{Archive.swift,Audio.swift,Drive.swift,Seal.swift,Escuta.swift,Recognition.swift,Tests.swift,build.sh,Info.plist,linux/Cargo.toml,linux/Cargo.lock,linux/build.sh,linux/janela.c,linux/src/main.rs} docs/escuta.md; do
  [[ -f "$name" && ! -L "$name" ]] || exit 1
  cp "$name" "$stage/$src/$name"
done
mkdir -p "$stage/$src/.github/workflows" "$stage/$src/.githooks"
cp .github/workflows/{release,docs}.yml "$stage/$src/.github/workflows/"
cp .githooks/pre-commit "$stage/$src/.githooks/"
cp "${files[@]}" "$stage/$kit/"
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
cat > escuta_payload_darwin_arm64.go <<'GO'
package main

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
  GOOS=$os GOARCH=$arch go build -trimpath -buildvcs=false -ldflags="-s -w -X main.buildVersion=$version" -o "$out/murilinho" .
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
mv escuta_payload_darwin_arm64.go escuta-payload.zip "$stage/.inputs/"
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
cp "$src/instalar.sh" instalar.sh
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
