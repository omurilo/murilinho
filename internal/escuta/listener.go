package escuta

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/release"
)

// listenerFiles is all that the package may bring: the transcriber, its models
// and the window.
var listenerFiles = map[string]os.FileMode{"escuta-asr": 0700, "escuta-janela": 0700, "en-es-it-pt.tzf": 0600, "silero_vad.onnx": 0600, "TinyASR-LICENSE": 0600}

// installListener downloads the transcriber of this version, signed with the
// key of the releases.
func installListener(ctx context.Context) error {
	if !slices.Contains([]string{"amd64", "arm64"}, runtime.GOARCH) {
		return errors.New("não há transcritor para este processador")
	}
	if !release.Pattern.MatchString(release.Version) {
		return errors.New("esta é uma compilação local. Compile o transcritor com escuta/linux/build.sh")
	}
	folder, err := dataFolder()
	if err != nil {
		return err
	}
	fmt.Println("Baixando o transcritor e os modelos, perto de 35 MB.")
	data, err := release.Download(ctx, release.Version, "murilinho-escuta-linux-"+runtime.GOARCH+".zip", 96<<20)
	if err != nil {
		return err
	}
	if err = placeListener(folder, data); err != nil {
		return err
	}
	if exe, err := os.Executable(); err == nil {
		if err = placeShortcut(filepath.Dir(folder), exe); err != nil {
			fmt.Println("Não consegui criar o atalho no menu. Use murilinho escuta open.")
		}
	}
	if err := (desk{folder: folder}).opens(); err != nil && err.Error() == noLibrary {
		fmt.Println("Instalado, mas " + noLibrary + ". No terminal, o murilinho escuta record já funciona.")
		return nil
	}
	fmt.Println("Pronto. Abra Murilinho Escuta no menu de aplicativos ou rode murilinho escuta open.")
	return nil
}

// listenerVersion changes only when the transcriber or its models change, so
// an ordinary update does not download them again.
const listenerVersion = "1"

func listenerOld(folder string) bool {
	b, err := os.ReadFile(filepath.Join(folder, "motor", "versao"))
	return base.Exists(filepath.Join(folder, "motor", "escuta-asr")) && (err != nil || strings.TrimSpace(string(b)) != listenerVersion)
}

func placeListener(folder string, data []byte) error {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return errors.New("pacote inválido")
	}
	if err = os.MkdirAll(folder, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(folder, ".motor-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	seen := map[string]bool{}
	for _, f := range z.File {
		mode, ok := listenerFiles[f.Name]
		if !ok || seen[f.Name] || !f.Mode().IsRegular() || f.UncompressedSize64 > 128<<20 {
			return errors.New("conteúdo inesperado no pacote do transcritor")
		}
		seen[f.Name] = true
		src, err := f.Open()
		if err != nil {
			return err
		}
		b, err := release.ReadLimited(src, 128<<20)
		src.Close()
		if err == nil {
			err = os.WriteFile(filepath.Join(stage, f.Name), b, mode)
		}
		if err != nil {
			return err
		}
	}
	if len(seen) != len(listenerFiles) {
		return errors.New("pacote incompleto do transcritor")
	}
	if err = os.WriteFile(filepath.Join(stage, "versao"), []byte(listenerVersion+"\n"), 0600); err != nil {
		return err
	}
	target, old := filepath.Join(folder, "motor"), filepath.Join(folder, ".motor-anterior")
	if err = os.RemoveAll(old); err != nil {
		return err
	}
	if base.Exists(target) {
		if err = os.Rename(target, old); err != nil {
			return err
		}
	}
	if err = os.Rename(stage, target); err != nil {
		_ = os.Rename(old, target)
		return err
	}
	return os.RemoveAll(old)
}

// Refresh brings the transcriber that this version needs, only where
// the owner already installed one.
func Refresh(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	folder, err := dataFolder()
	if err != nil || !listenerOld(folder) {
		return err
	}
	return installListener(ctx)
}
