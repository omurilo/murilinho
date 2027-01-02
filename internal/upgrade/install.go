// Package upgrade swaps the installed program for another version and goes back
// when the new one does not start. It touches only a program of its own, inside
// a private profile. What a version contains comes from internal/release.
package upgrade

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

// HandoverFormat is the way two versions share the work. During a swap two controllers coexist. The new one owns Slack, the
// panel and the queue. The retiring one only finishes what it was running, and
// both talk through SQLite. Raise this number when a schema change would break
// a controller of the previous number: the swap then waits, as it used to.
const HandoverFormat = "handover-1"

// ProfileFormat is the shape of the profile. Bump it when a profile migration would prevent switching back.
const ProfileFormat = "profile-1"

// Kind says how this program was installed: local, Homebrew or externo.
//
// Only replace our own executable in the private profile. Never mutate
// a symlink, a Homebrew keg, a development build or a shared installation.
func Kind(root string) string {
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
	if path != filepath.Join(root, "murilinho") || !base.In(runtime.GOOS+"/"+runtime.GOARCH, release.Platforms...) || !release.Pattern.MatchString(release.Version) {
		return "externo"
	}
	dir, err := os.Lstat(root)
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0077 != 0 {
		return "externo"
	}
	return "local"
}

// Lock keeps two swaps or a swap and a start from running together.
func Lock(root string) (*os.File, error) {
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

// ErrStartUnknown means that the new process may still be starting, so nothing
// is undone.
var ErrStartUnknown = errors.New("inicialização ainda não confirmada, confira status")

// Replacement is a prepared version, waiting for its turn with the lock held.
type Replacement struct {
	Path, Tag, Digest string
	Lock              *os.File
	Handover          bool // the staged version can start while this one finishes
}

func (u *Replacement) Error() string { return "atualização preparada" }

// Discard removes the prepared file and releases the lock.
func (u *Replacement) Discard() {
	os.Remove(u.Path)
	u.Lock.Close()
}

// Stage writes a program beside the current one, ready for the rename.
func Stage(root string, data []byte) (string, error) {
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

// Digest identifies the bytes of a program.
func Digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func prepare(ctx context.Context, root, tag string, data []byte) (*Replacement, error) {
	if Kind(root) != "local" {
		return nil, errors.New("instalação externa")
	}
	lock, err := Lock(root)
	if err != nil {
		return nil, err
	}
	path, err := Stage(root, data)
	if err != nil {
		lock.Close()
		return nil, err
	}
	u := &Replacement{Path: path, Tag: tag, Digest: Digest(data), Lock: lock}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probe, path, "version").Output()
	if err != nil || strings.TrimSpace(string(out)) != tag+" "+ProfileFormat {
		u.Discard()
		return nil, errors.New("versão ou formato do perfil incompatível")
	}
	u.Handover = AcceptsHandover(ctx, path)
	return u, nil
}

// Replace by rename on one filesystem. Keep the old inode until the
// Replacement has obtained its own live PID lock. Never restore old data.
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
		if errors.Is(err, ErrStartUnknown) {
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

// AcceptsHandover asks the staged binary. Older versions ignore the argument
// and answer only with their version, so a rollback to one of them waits.
func AcceptsHandover(ctx context.Context, path string) bool {
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probe, path, "version", "handover").Output()
	return err == nil && strings.TrimSpace(string(out)) == HandoverFormat
}
