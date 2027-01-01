package escuta

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// scripts/package.sh supplies the pinned app inside the signed release binary.
// Development builds and unrelated CLI invocations never install it.
var macBundle []byte

const appName = "Murilinho Escuta.app"

// Bundled reports whether this binary brings the app for the Mac.
func Bundled() bool { return len(macBundle) > 0 }

// InstallMac puts the app in the applications of the user, once.
func InstallMac(ctx context.Context) error {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" || len(macBundle) == 0 {
		return errors.New("Escuta disponível no pacote oficial para Mac com Apple Silicon")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	version, err := exec.CommandContext(ctx, "/usr/bin/sw_vers", "-productVersion").Output()
	if err != nil {
		return err
	}
	major, _, _ := strings.Cut(strings.TrimSpace(string(version)), ".")
	if n, err := strconv.Atoi(major); err != nil || n < 15 {
		return errors.New("Escuta requer macOS 15 ou posterior")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	return placeApp(filepath.Join(home, "Applications"), "/Applications", macBundle, func(app string) error {
		return exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", app).Run()
	})
}

func placeApp(apps, shared string, payload []byte, verify func(string) error) error {
	target := filepath.Join(apps, appName)
	for _, path := range []string{target, filepath.Join(shared, appName)} {
		info, err := os.Lstat(path)
		if err == nil {
			if !info.IsDir() {
				return errors.New("destino do Escuta ocupado")
			}
			return nil // Preserve manual installations and running recordings.
		}
		if !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.MkdirAll(apps, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(apps, ".escuta-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	app := filepath.Join(stage, appName)
	z, err := zip.NewReader(bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		return err
	}
	// Only materialize the signed application. The other entries are documentation.
	files := map[string]os.FileMode{
		"Info.plist": 0600, "MacOS/Escuta": 0700, "_CodeSignature/CodeResources": 0600,
		"Resources/en-es-it-pt.tzf": 0600, "Resources/silero_vad.onnx": 0600, "Resources/TinyASR-LICENSE": 0600,
	}
	for _, file := range z.File {
		name, ok := strings.CutPrefix(file.Name, appName+"/Contents/")
		if !ok || file.FileInfo().IsDir() {
			continue
		}
		mode, ok := files[name]
		if !ok || !file.Mode().IsRegular() || file.UncompressedSize64 == 0 || file.UncompressedSize64 > 64<<20 {
			return errors.New("conteúdo inválido no pacote do Escuta")
		}
		delete(files, name)
		if err := extractFile(file, filepath.Join(app, "Contents", name), mode); err != nil {
			return err
		}
	}
	if len(files) != 0 {
		return errors.New("pacote incompleto do Escuta")
	}
	if err := verify(app); err != nil {
		return fmt.Errorf("assinatura do Escuta: %w", err)
	}
	return os.Rename(app, target)
}

func extractFile(file *zip.File, path string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	src, err := file.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if closeErr := dst.Close(); err == nil {
		err = closeErr
	}
	return err
}
