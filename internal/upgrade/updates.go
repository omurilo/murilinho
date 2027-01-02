package upgrade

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
	"murilinho/internal/store"
)

// Status says the version, the channel and the last result.
func Status(tx *sql.Tx, root string) string {
	kind := Kind(root)
	if kind == "Homebrew" {
		return release.Version + " · Homebrew · use brew upgrade omurilo/tap/murilinho"
	}
	if kind != "local" {
		return release.Version + " · instalação externa ou de desenvolvimento. Use um release dentro do perfil privado (modo 700)."
	}
	return fmt.Sprintf("%s · %s · canal %s · %s", release.Version, store.Conf(tx, "update_mode", "manual"), store.Conf(tx, "update_channel", "estável"), store.Conf(tx, "update_result", "Aguardando consulta."))
}

// Updater looks for new versions and swaps the program of one profile. How to
// start it, tell the owner and ask about running work belongs to the program.
type Updater struct {
	DB   *sql.DB
	Root string
	// Start launches the installed program and waits until it answers.
	Start func() error
	// Alive reports a controller at work in this profile.
	Alive func() bool
	// Notify tells the owner.
	Notify func(ctx context.Context, text string)
	// Finishing says what the previous version still does, or "".
	Finishing func() string
}

// Command registers what the owner asked. The caller checks that cmd is one of
// the update commands, already with accents.
func Command(tx *sql.Tx, root, cmd string) (string, error) {
	if cmd == "atualização status" || Kind(root) != "local" {
		return Status(tx, root), nil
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
		return Status(tx, root), nil
	}
}

type plan struct{ action, channel, mode, last, previous, digest string }

func (r Updater) take(now int64) (p plan, err error) {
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
func (r Updater) resolve(ctx context.Context, p plan) (*Replacement, string, error) {
	if p.action == "rollback" {
		b, err := os.ReadFile(filepath.Join(r.Root, "murilinho.previous"))
		if err != nil || !release.Pattern.MatchString(p.previous) || Digest(b) != p.digest {
			return nil, "", errors.New("sem versão anterior íntegra")
		}
		u, err := prepare(ctx, r.Root, p.previous, b)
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
	u, err := prepare(ctx, r.Root, tag, b)
	return u, "", err
}

// Watch looks for versions and owner requests until one is ready to install.
func (r Updater) Watch(ctx context.Context, ready chan<- *Replacement) {
	if Kind(r.Root) != "local" {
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
			p, err := r.take(now.Unix())
			if err != nil || p.action == "" {
				continue
			}
			u, msg, err := r.resolve(ctx, p)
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
						u.Discard()
						continue
					}
				}
				r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_result',?)", "Aguardando trabalhos ativos para instalar "+u.Tag)
				select {
				case ready <- u:
				case <-ctx.Done():
					u.Discard()
				}
				return
			}
			if _, e := r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_result',?),('update_busy',''),('update_notified',?)", msg, msg); e != nil {
				continue
			}
			if p.action != "check" || (msg != p.last && (strings.HasPrefix(msg, "Disponível") || (err != nil && p.mode == "auto"))) {
				r.Notify(ctx, msg)
			}
		}
	}
}

// Activate swaps the program for the prepared one and starts it.
func (r Updater) Activate(u *Replacement) error {
	defer u.Discard()
	if base.Exists(filepath.Join(r.Root, "supervision.disabled")) {
		return nil
	}
	exe := filepath.Join(r.Root, "murilinho")
	start := r.Start
	// The drain may have taken hours. Recheck the staged bytes before swapping.
	candidate, err := os.ReadFile(u.Path)
	info, statErr := os.Lstat(u.Path)
	if err != nil || statErr != nil || !info.Mode().IsRegular() || Digest(candidate) != u.Digest {
		r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_mode','manual'),('update_result','Pacote alterado durante a espera.')")
		r.Notify(context.Background(), "Atualização cancelada. O pacote mudou durante a espera.")
		return start()
	}
	old, err := os.ReadFile(exe)
	if err == nil {
		_, err = r.DB.Exec("INSERT OR REPLACE INTO config VALUES('previous_tag',?),('previous_digest',?),('update_result',?)", release.Version, Digest(old), "Iniciando "+u.Tag)
	}
	if err == nil {
		err = replaceAndStart(r.Root, u.Path, start)
	}
	msg := "Murilinho atualizado para " + u.Tag + ". Novidades: " + release.Page + "tag/" + u.Tag
	if text := r.Finishing(); text != "" {
		msg += "\n" + text + ", sem interromper."
	}
	if err != nil {
		msg = "Falha ao ativar " + u.Tag + ". Atualização automática pausada."
		r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_mode','manual')")
		if !errors.Is(err, ErrStartUnknown) {
			if !r.Alive() && base.Exists(u.Path) && !base.Exists(filepath.Join(r.Root, "supervision.disabled")) {
				_ = start()
			}
			if r.Alive() {
				msg += " Controlador ativo. Confira a versão com atualização status."
			}
		}
	}
	r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_result',?)", msg)
	r.Notify(context.Background(), msg)
	return err
}
