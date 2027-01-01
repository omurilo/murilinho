package app

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"murilinho/internal/base"
)

// The profile holds everything of one person: persona, automation.json,
// credentials, queue and the executable. It lives in ~/.murilinho.
const (
	homeFolder   = ".murilinho"
	homeVariable = "MURILINHO_HOME"
)

func isProfile(dir string) bool {
	for _, name := range []string{"identity.json", "engine.sqlite3", "engine.enabled", "go.enabled"} {
		if base.Exists(filepath.Join(dir, name)) {
			return true
		}
	}
	return false
}

// findProfile keeps every existing installation working. An explicit choice
// wins, then a profile in the current folder or next to the executable, then
// the default place, then the folder used by the first installers.
func findProfile(cwd, exe, home, chosen string) (string, error) {
	if chosen != "" {
		if !filepath.IsAbs(chosen) {
			return "", errors.New(homeVariable + " precisa ser um caminho completo")
		}
		return filepath.Clean(chosen), nil
	}
	if isProfile(cwd) {
		return cwd, nil
	}
	if exe != "" {
		if dir := filepath.Dir(exe); isProfile(dir) {
			return dir, nil
		}
	}
	if home == "" {
		return "", errors.New("pasta pessoal não encontrada. Defina " + homeVariable)
	}
	standard := filepath.Join(home, homeFolder)
	if old := filepath.Join(home, "Library", "Application Support", "Murilinho"); !isProfile(standard) && isProfile(old) {
		return old, nil
	}
	return standard, nil
}

// enterProfile makes the profile the current folder. Only setup creates it.
func enterProfile(create bool) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	exe, err := os.Executable()
	if err == nil {
		if real, e := filepath.EvalSymlinks(exe); e == nil {
			exe = real
		}
	} else {
		exe = ""
	}
	home, _ := os.UserHomeDir()
	root, err := findProfile(cwd, exe, home, os.Getenv(homeVariable))
	if err != nil {
		return "", err
	}
	if create && !base.Exists(root) {
		if err = os.MkdirAll(root, 0700); err != nil {
			return "", err
		}
	}
	info, err := os.Stat(root)
	if os.IsNotExist(err) {
		return "", errors.New("nenhum perfil em " + root + ". Rode murilinho setup")
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New(root + " não é uma pasta")
	}
	if root != cwd {
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Getuid() {
			return "", errors.New(root + " pertence a outra conta")
		}
		if create && !isProfile(root) && info.Mode().Perm()&0077 != 0 {
			return "", errors.New(root + " está aberta para outras contas. Rode chmod 700 nela")
		}
		if err = os.Chdir(root); err != nil {
			return "", err
		}
	}
	// The same form the shell would give, so paths compare equal everywhere.
	return os.Getwd()
}
