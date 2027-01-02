package rules

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var secretPath = regexp.MustCompile(`(?i)(^|/)(\.env[^/]*|\.npmrc|\.netrc|\.pgpass|\.ssh|\.gnupg|\.aws|\.kube|\.docker|\.vault-token|[^/]*(token|secret|credential|password|senha|cookiejar)[^/]*|cookies?([-_.][^/]*)?\.(txt|json|jar|sqlite|db)|cookies|auth\.json|id_(rsa|ed25519|ecdsa)[^/]*|[^/]*\.(pem|key|p12|pfx|tfstate|tfvars|sqlite3)([.-][^/]*)?)(/|$)`)

func holdsProfile(root, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), root)
	return err != nil || rel == "." || rel != ".." && !strings.HasPrefix(rel, "../")
}

func resolve(dir, p string) string {
	if home, err := os.UserHomeDir(); err == nil && (p == "~" || strings.HasPrefix(p, "~/")) {
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return filepath.Clean(p)
}

// secretPlace is secretFile for what a tool opens: it follows links, and a
// folder only counts when it was made to hold secrets.
func secretPlace(p string) bool {
	for _, p := range []string{p, RealPath(p)} {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			if hardSecret.MatchString(p+"/") || secretFolder.MatchString(p+"/") {
				return true
			}
		} else if secretFile(p) {
			return true
		}
	}
	return false
}

func freePath(root, file string) bool {
	return memoryNote.FindString(file) == file && file != "" || !secretFile(file) && !protectedName.MatchString(file) && !protectedPath(root, file)
}

// protectedPath covers the private profile itself. The folders of attachments
// and drafts, and a repository checked out inside the profile are ordinary work.
func protectedPath(root, file string) bool {
	root = RealPath(root)
	file = RealPath(file)
	rel, err := filepath.Rel(root, file)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "files/") || strings.HasPrefix(rel, "tmp/") || strings.HasPrefix(rel, "scratchpad/") {
		return false
	}
	for dir := filepath.Dir(file); len(dir) > len(root); dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return false
		}
	}
	return true
}

// RealPath resolves links even when the last parts do not exist yet.
func RealPath(p string) string {
	p = filepath.Clean(p)
	for dir, rest := p, ""; ; dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
		if dir == filepath.Dir(dir) {
			return p
		}
	}
}

// secretFile judges the file itself and folders made to hold secrets. A project
// folder or a source file that only has such a word in its name is not one.
func secretFile(file string) bool {
	if hardSecret.MatchString(file) {
		return true
	}
	if sourceFile.MatchString(file) || (projectScript.MatchString(file) || workLog.MatchString(file)) && !secretFolder.MatchString(file) || secretReference.MatchString(filepath.Base(file)) {
		return false
	}
	if secretFolder.MatchString(file) {
		return true
	}
	return secretPath.MatchString(filepath.Base(file)) && !trackedTemplate(file)
}

// trackedTemplate reports a manifest under version control, such as
// google-credentials.yaml in a chart: it says where a secret comes from.
func trackedTemplate(file string) bool {
	if !templateFile.MatchString(file) || !filepath.IsAbs(file) {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "git", "-C", filepath.Dir(file), "ls-files", "--error-unmatch", "--", filepath.Base(file)).Run() == nil
}

// SecretName reports a file whose name says that it holds a credential.
func SecretName(file string) bool { return secretPath.MatchString(filepath.Base(file)) }

// NamesSecret reports a command that mentions a credential in any way.
func NamesSecret(command string) bool {
	return sensitiveCommand.MatchString(command) || secretPath.MatchString(command)
}
