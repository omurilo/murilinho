package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEscutaInstallation(t *testing.T) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range []string{"Info.plist", "MacOS/Escuta", "Resources/en-es-it-pt.tzf", "Resources/silero_vad.onnx", "Resources/TinyASR-LICENSE", "_CodeSignature/CodeResources"} {
		f, err := w.Create(escutaName + "/Contents/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte("test")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	if len(escutaBundle) > 0 {
		data = escutaBundle
	}
	apps, shared := t.TempDir(), t.TempDir()
	target := filepath.Join(apps, escutaName)
	reject := errors.New("test verification failed")
	fail := func(string) error { return reject }
	if err := placeEscuta(apps, shared, data, fail); !errors.Is(err, reject) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(apps); err != nil || len(entries) > 0 {
		t.Fatal("partial installation")
	}
	if err := placeEscuta(apps, shared, []byte("invalid"), fail); err == nil {
		t.Fatal("accepted corrupt package")
	}
	verify := func(path string) error {
		for _, name := range []string{"MacOS/Escuta", "Resources/en-es-it-pt.tzf", "Resources/silero_vad.onnx"} {
			info, err := os.Stat(filepath.Join(path, "Contents", name))
			if err != nil || info.Size() == 0 || name == "MacOS/Escuta" && info.Mode().Perm()&0100 == 0 {
				t.Fatal(name, err)
			}
		}
		return nil
	}
	if err := placeEscuta(apps, shared, data, verify); err != nil {
		t.Fatal(err)
	}
	if err := verify(target); err != nil {
		t.Fatal(err)
	}
	if err := placeEscuta(apps, shared, nil, fail); err != nil {
		t.Fatal("overwrote user app", err)
	}
	if err := placeEscuta(shared, apps, nil, fail); err != nil {
		t.Fatal("ignored shared app", err)
	}
}
