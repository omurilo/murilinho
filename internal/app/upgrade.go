package app

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/upgrade"
)

// updater connects the version swap to this program: how it starts, who is told
// and what the previous version is still doing.
func (r Runtime) updater() upgrade.Updater {
	return upgrade.Updater{
		DB: r.DB, Root: r.Root,
		Start:     func() error { return launchDaemon(r.Root, filepath.Join(r.Root, "murilinho")) },
		Alive:     func() bool { _, err := livePID(r.Root); return err == nil },
		Finishing: func() string { return retiringText(r.DB, r.Root) },
		Notify: func(ctx context.Context, text string) {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_, _ = (slack.Client{Root: r.Root}).Call(ctx, "chat.postMessage", Event{"channel": event.BotDM, "text": text, "unfurl_links": false, "unfurl_media": false})
		},
	}
}

func updateCommand(tx *sql.Tx, root, cmd string) (string, error) {
	cmd = strings.NewReplacer("atualizacao", "atualização", "estavel", "estável").Replace(cmd)
	if k, _ := matchCommand(cmd); k != "updates" {
		return "", approval.Refused("Comando de atualização inválido.")
	}
	return upgrade.Command(tx, root, cmd)
}
