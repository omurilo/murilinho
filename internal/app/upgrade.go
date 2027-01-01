package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/release"
)

// Bump when a profile migration would prevent switching back.
const profileFormat = "profile-1"

// Only replace our own executable in the private profile. Never mutate
// a symlink, a Homebrew keg, a development build or a shared installation.
func installKind(root string) string {
	exe, err := os.Executable()
	if err != nil {
		return "externo"
	}
	path, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "externo"
	}
	if strings.Contains(path, "/Cellar/murilinho/") {
		return "Homebrew"
	}
	if path != filepath.Join(root, "murilinho") || !panelIn(runtime.GOOS+"/"+runtime.GOARCH, release.Platforms...) || !release.Pattern.MatchString(release.Version) {
		return "externo"
	}
	dir, err := os.Lstat(root)
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 {
		return "externo"
	}
	return "local"
}
func updateLock(root string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(root, "update.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("troca de versão em andamento")
	}
	return f, nil
}

type replacement struct {
	path, tag, digest string
	lock              *os.File
	handover          bool // the staged version can start while this one finishes
}

func (u *replacement) Error() string { return "atualização preparada" }
func (u *replacement) discard() {
	os.Remove(u.path)
	u.lock.Close()
}

func stageBinary(root string, data []byte) (string, error) {
	f, err := os.CreateTemp(root, ".murilinho-next-*")
	if err != nil {
		return "", err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Chmod(0700)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
func binaryDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func prepareReplacement(ctx context.Context, root, tag string, data []byte) (*replacement, error) {
	if installKind(root) != "local" {
		return nil, errors.New("instalação externa")
	}
	lock, err := updateLock(root)
	if err != nil {
		return nil, err
	}
	path, err := stageBinary(root, data)
	if err != nil {
		lock.Close()
		return nil, err
	}
	u := &replacement{path: path, tag: tag, digest: binaryDigest(data), lock: lock}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probe, path, "version").Output()
	if err != nil || strings.TrimSpace(string(out)) != tag+" "+profileFormat {
		u.discard()
		return nil, errors.New("versão ou formato do perfil incompatível")
	}
	u.handover = acceptsHandover(ctx, path)
	return u, nil
}

// Replace by rename on one filesystem. Keep the old inode until the
// replacement has obtained its own live PID lock. Never restore old data.
func replaceAndStart(root, next string, start func() error) error {
	current := filepath.Join(root, "murilinho")
	previous := current + ".previous"
	backup := next + ".old"
	if err := os.Link(current, backup); err != nil {
		return err
	}
	defer os.Remove(backup)
	if err := os.Rename(backup, previous); err != nil {
		return err
	}
	if err := os.Rename(next, current); err != nil {
		return err
	}
	if err := start(); err != nil {
		if errors.Is(err, errStartUnknown) {
			return err
		}
		if e := os.Rename(previous, current); e != nil {
			return fmt.Errorf("falha ao restaurar: %w", e)
		}
		if e := start(); e != nil {
			return fmt.Errorf("versão restaurada mas inativa: %w", e)
		}
		return errors.New("inicialização falhou, versão anterior restaurada")
	}
	return nil
}

func (r Runtime) activate(u *replacement) error {
	defer u.discard()
	if base.Exists(filepath.Join(r.Root, "supervision.disabled")) {
		return nil
	}
	exe := filepath.Join(r.Root, "murilinho")
	start := func() error { return launchDaemon(r.Root, exe) }
	// The drain may have taken hours. Recheck the staged bytes before swapping.
	candidate, err := os.ReadFile(u.path)
	info, statErr := os.Lstat(u.path)
	if err != nil || statErr != nil || !info.Mode().IsRegular() || binaryDigest(candidate) != u.digest {
		r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_mode','manual'),('update_result','Pacote alterado durante a espera.')")
		r.updateNotice(context.Background(), "Atualização cancelada. O pacote mudou durante a espera.")
		return start()
	}
	old, err := os.ReadFile(exe)
	if err == nil {
		_, err = r.DB.Exec("INSERT OR REPLACE INTO config VALUES('previous_tag',?),('previous_digest',?),('update_result',?)", release.Version, binaryDigest(old), "Iniciando "+u.tag)
	}
	if err == nil {
		err = replaceAndStart(r.Root, u.path, start)
	}
	msg := "Murilinho atualizado para " + u.tag + ". Novidades: " + release.Page + "tag/" + u.tag
	if text := retiringText(r.DB, r.Root); text != "" {
		msg += "\n" + text + ", sem interromper."
	}
	if err != nil {
		msg = "Falha ao ativar " + u.tag + ". Atualização automática pausada."
		r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_mode','manual')")
		if !errors.Is(err, errStartUnknown) {
			if _, e := livePID(r.Root); e != nil && base.Exists(u.path) && !base.Exists(filepath.Join(r.Root, "supervision.disabled")) {
				_ = start()
			}
			if _, e := livePID(r.Root); e == nil {
				msg += " Controlador ativo. Confira a versão com atualização status."
			}
		}
	}
	r.DB.Exec("INSERT OR REPLACE INTO config VALUES('update_result',?)", msg)
	r.updateNotice(context.Background(), msg)
	return err
}
