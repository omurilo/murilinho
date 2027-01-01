package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/release"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

func updateStatus(tx *sql.Tx, root string) string {
	kind := installKind(root)
	if kind == "Homebrew" {
		return release.Version + " · Homebrew · use brew upgrade omurilo/tap/murilinho"
	}
	if kind != "local" {
		return release.Version + " · instalação externa ou de desenvolvimento. Use um release dentro do perfil privado (modo 700)."
	}
	return fmt.Sprintf("%s · %s · canal %s · %s", release.Version, store.Conf(tx, "update_mode", "manual"), store.Conf(tx, "update_channel", "estável"), store.Conf(tx, "update_result", "Aguardando consulta."))
}
func updateCommand(tx *sql.Tx, root, cmd string) (string, error) {
	cmd = strings.NewReplacer("atualizacao", "atualização", "estavel", "estável").Replace(cmd)
	if k, _ := matchCommand(cmd); k != "updates" {
		return "", panelError("Comando de atualização inválido.")
	}
	if cmd == "atualização status" || installKind(root) != "local" {
		return updateStatus(tx, root), nil
	}
	if store.Conf(tx, "update_request", "") != "" || store.Conf(tx, "update_busy", "") != "" {
		return "Atualização em andamento. Consulte atualização status.", nil
	}
	switch cmd {
	case "atualizar", "rollback":
		_, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('update_request',?),('update_result','Pedido registrado.')", cmd)
		return "Pedido registrado. O controlador vai conferir a versão e aguardar os trabalhos ativos antes de trocar.", err
	default:
		key, value := "update_mode", strings.TrimPrefix(cmd, "atualização ")
		if strings.HasPrefix(value, "canal ") {
			key, value = "update_channel", strings.TrimPrefix(value, "canal ")
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES(?,?),('update_next','0'),('update_result','Aguardando consulta.')", key, value); err != nil {
			return "", err
		}
		return updateStatus(tx, root), nil
	}
}
func (r Runtime) updateNotice(ctx context.Context, msg string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, _ = (slack.Client{Root: r.Root}).Call(ctx, "chat.postMessage", Event{"channel": botDM, "text": msg, "unfurl_links": false, "unfurl_media": false})
}

type updatePlan struct{ action, channel, mode, last, previous, digest string }

func (r Runtime) takeUpdate(now int64) (p updatePlan, err error) {
	err = store.Tx(r.DB, func(tx *sql.Tx) error {
		p.action = store.Conf(tx, "update_request", "")
		var due int64
		if e := tx.QueryRow("SELECT coalesce((SELECT value FROM config WHERE key='update_next'),0)").Scan(&due); e != nil {
			return e
		}
		if p.action == "" && due > now {
			return nil
		}
		if p.action == "" {
			p.action = "check"
		}
		p.channel = store.Conf(tx, "update_channel", "estável")
		p.mode = store.Conf(tx, "update_mode", "manual")
		p.last = store.Conf(tx, "update_notified", "")
		p.previous = store.Conf(tx, "previous_tag", "")
		p.digest = store.Conf(tx, "previous_digest", "")
		_, e := tx.Exec("INSERT OR REPLACE INTO config VALUES('update_request',''),('update_busy','1'),('update_result','Verificando versão…'),('update_next',?)", now+21600)
		return e
	})
	return
}
func (r Runtime) resolveUpdate(ctx context.Context, p updatePlan) (*replacement, string, error) {
	if p.action == "rollback" {
		b, err := os.ReadFile(filepath.Join(r.Root, "murilinho.previous"))
		if err != nil || !release.Pattern.MatchString(p.previous) || binaryDigest(b) != p.digest {
			return nil, "", errors.New("sem versão anterior íntegra")
		}
		u, err := prepareReplacement(ctx, r.Root, p.previous, b)
		return u, "", err
	}
	tag, err := release.Check(ctx, p.channel == "beta")
	if err != nil {
		return nil, "", err
	}
	if tag == "" {
		return nil, "Sem versão mais nova neste canal.", nil
	}
	if p.mode != "auto" && p.action != "atualizar" {
		return nil, "Disponível " + tag + ". Novidades: " + release.Page + "tag/" + tag, nil
	}
	b, err := release.Binary(ctx, tag)
	if err != nil {
		return nil, "", err
	}
	u, err := prepareReplacement(ctx, r.Root, tag, b)
	return u, "", err
}
func (r Runtime) watchUpdates(ctx context.Context, ready chan<- *replacement) {
	if installKind(r.Root) != "local" {
		return
	}
	// A claimed request is never replayed after a crash.
	if _, err := r.DB.Exec("DELETE FROM config WHERE key='update_busy'"); err != nil {
		return
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			p, err := r.takeUpdate(now.Unix())
			if err != nil || p.action == "" {
				continue
			}
			u, msg, err := r.resolveUpdate(ctx, p)
			if err != nil {
				msg = "Atualização não aplicada. " + base.SafeText(err.Error(), 140)
				var fileErr *os.PathError
				if errors.As(err, &fileErr) {
					msg = "Falha ao preparar atualização. Confira o espaço livre e as permissões do perfil."
				}
			}
			if u != nil {
				if p.action == "rollback" {
					if _, e := r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_mode','manual')"); e != nil {
						u.discard()
						continue
					}
				}
				r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_result',?)", "Aguardando trabalhos ativos para instalar "+u.tag)
				select {
				case ready <- u:
				case <-ctx.Done():
					u.discard()
				}
				return
			}
			if _, e := r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_result',?),('update_busy',''),('update_notified',?)", msg, msg); e != nil {
				continue
			}
			if p.action != "check" || (msg != p.last && (strings.HasPrefix(msg, "Disponível") || (err != nil && p.mode == "auto"))) {
				r.updateNotice(ctx, msg)
			}
		}
	}
}
