package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// restoreEscuta rebuilds a session from its sealed copy. Every part is checked
// with the key of this computer, and a session that exists is never replaced.
func restoreEscuta(from io.Reader, folder string, key []byte) (string, error) {
	invalid := errors.New("cópia incompleta ou inválida")
	r := bufio.NewReader(from)
	head := make([]byte, 40)
	if _, err := io.ReadFull(r, head); err != nil || string(head[:4]) != "MES1" || !escutaID.Match(head[4:]) {
		return "", invalid
	}
	id := string(head[4:])
	target := filepath.Join(folder, id)
	if exists(target) {
		return "", errors.New("esta sessão já existe aqui. Nada foi alterado")
	}
	if err := os.MkdirAll(folder, 0700); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(folder, ".restaura-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err = os.Mkdir(filepath.Join(stage, id), 0700); err != nil {
		return "", err
	}
	unpack := func(name string) error {
		var n uint64
		if binary.Read(r, binary.BigEndian, &n) != nil || n < 28 || n > escutaPart {
			return invalid
		}
		f, err := os.OpenFile(filepath.Join(stage, id, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		got, err := io.CopyN(f, r, int64(n))
		if e := f.Close(); err == nil {
			err = e
		}
		if err == io.EOF || got != int64(n) {
			return invalid
		}
		return err
	}
	if err = unpack("index.mes"); err != nil {
		return "", err
	}
	a, err := openEscuta(stage, id, key)
	if err != nil {
		return "", err
	}
	rec, err := a.load()
	if err != nil {
		return "", errors.New("esta cópia foi feita em outro computador ou com outra chave")
	}
	for i := range rec.Chunks {
		name := fmt.Sprintf("%d.mes", i)
		if err = unpack(name); err != nil {
			return "", err
		}
		if _, _, err = a.read(name); err != nil {
			return "", err
		}
	}
	if _, err = r.ReadByte(); err != io.EOF {
		return "", invalid
	}
	return id, os.Rename(filepath.Join(stage, id), target)
}

// escutaDrive keeps sealed copies in Google Drive through rclone, with a
// configuration of its own. It only sees the files that it created.
type escutaDrive struct {
	folder string
	run    func(ctx context.Context, args ...string) (string, error)
}

const driveRemote = "escuta:"

var driveName = regexp.MustCompile(`^Escuta-([0-9]{10})-[A-F0-9-]{36}\.mespack$`)

func newEscutaDrive(folder string) escutaDrive {
	return escutaDrive{folder: folder, run: func(ctx context.Context, args ...string) (string, error) {
		if _, err := exec.LookPath("rclone"); err != nil {
			return "", errors.New("falta o programa rclone, que conecta o Google Drive")
		}
		cmd := exec.CommandContext(ctx, "rclone", append([]string{"--ask-password=false", "--retries", "1", "--timeout", "2m"}, args...)...)
		// A setting of the owner's own rclone must not change where this goes.
		for _, v := range os.Environ() {
			if !strings.HasPrefix(v, "RCLONE_") {
				cmd.Env = append(cmd.Env, v)
			}
		}
		out, err := cmd.Output()
		if err != nil {
			return "", errors.New("o Google Drive não respondeu como esperado. Confira a conexão e o acesso da conta")
		}
		return string(out), nil
	}}
}

func (d escutaDrive) config() string  { return filepath.Join(d.folder, "drive.conf") }
func (d escutaDrive) connected() bool { return exists(d.config()) }

func (d escutaDrive) files(ctx context.Context, config string) ([]string, error) {
	out, err := d.run(ctx, "--config", config, "lsf", driveRemote, "--max-depth", "1", "--files-only", "--include", "Escuta-*.mespack")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range strings.Fields(out) {
		if driveName.MatchString(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	slices.Reverse(names)
	return names, nil
}

// connect opens the browser for the owner to choose the account. The previous
// account stays until the new one answers.
func (d escutaDrive) connect(ctx context.Context) error {
	if err := os.MkdirAll(d.folder, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(d.folder, ".drive-*.conf")
	if err != nil {
		return err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if _, err = d.run(ctx, "--config", tmp.Name(), "config", "create", "escuta", "drive", "scope", "drive.file", "config_is_local", "true"); err != nil {
		return err
	}
	if _, err = d.files(ctx, tmp.Name()); err != nil {
		return err
	}
	if err = os.Chmod(tmp.Name(), 0600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), d.config())
}

func (d escutaDrive) list(ctx context.Context) ([]string, error) {
	if !d.connected() {
		return nil, errors.New("conecte o Google Drive antes")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return d.files(ctx, d.config())
}

func (d escutaDrive) save(ctx context.Context, a *escutaArchive) error {
	if !d.connected() {
		return errors.New("conecte o Google Drive antes")
	}
	f, err := os.CreateTemp(d.folder, ".envio-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, _, err = a.snapshot(f)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	name := fmt.Sprintf("Escuta-%d-%s.mespack", time.Now().Unix(), newEscutaID())
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	_, err = d.run(ctx, "--config", d.config(), "copyto", f.Name(), driveRemote+name, "--immutable", "--checksum")
	return err
}

func (d escutaDrive) restore(ctx context.Context, name string, key []byte) (string, error) {
	if !driveName.MatchString(name) {
		return "", errors.New("cópia inválida")
	}
	if !d.connected() {
		return "", errors.New("conecte o Google Drive antes")
	}
	dir, err := os.MkdirTemp(d.folder, ".baixa-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "copia")
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	if _, err = d.run(ctx, "--config", d.config(), "copyto", driveRemote+name, path, "--max-transfer", "2G", "--cutoff-mode", "hard"); err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return restoreEscuta(f, d.folder, key)
}

// driveWhen is when a copy was sent, from its name.
func driveWhen(name string) time.Time {
	m := driveName.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}
	}
	var at int64
	_, _ = fmt.Sscan(m[1], &at)
	return time.Unix(at, 0)
}
