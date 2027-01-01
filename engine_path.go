package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// The service inherits the PATH of whoever started it, and a start by the
// system or by an update may miss the folder of an engine. Known folders are
// added at the end, so they never replace what the owner's PATH already finds.
var engineFolders = func() []string {
	home, _ := os.UserHomeDir()
	return []string{
		filepath.Join(home, ".local/bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
		"/home/linuxbrew/.linuxbrew/bin",
		filepath.Join(home, ".npm-global/bin"),
		"/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin",
		filepath.Join(home, "Applications/ChatGPT.app/Contents/Resources/codex-cli/bin"),
	}
}

const causeNoEngine = "engine_missing"

var enginePath sync.Mutex

// findEngine makes the executable of an engine reachable by name.
func findEngine(name string) error {
	if _, err := exec.LookPath(name); err == nil {
		return nil
	}
	if strings.Contains(name, "/") {
		return providerFailure(causeNoEngine)
	}
	enginePath.Lock()
	defer enginePath.Unlock()
	for _, dir := range engineFolders() {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		return os.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+dir)
	}
	return providerFailure(causeNoEngine)
}

// transportText explains a failure of the engine in the review notice.
func transportText(cause string) string {
	return map[string]string{
		"transport:" + causeNoEngine: "O executável do motor não foi encontrado neste computador. Instale-o ou inclua a pasta dele no PATH e retome.",
		"transport:engine_start":     "O motor foi encontrado, mas não abriu. Rode-o no terminal para ver o erro.",
		"transport:engine_closed":    "O motor fechou antes de responder. Confira as etapas e os efeitos antes de continuar.",
		"transport:interrupted":      "O serviço parou durante a execução. Confira as etapas e os efeitos antes de continuar.",
	}[cause]
}
