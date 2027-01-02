package rules

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

// Another person's request runs with the owner's machine and accounts, so the
// private files of the profile stay closed to it: they hold the owner's
// conversations. Code changes happen in work copies.
const (
	heldPrivate = "arquivos privados do bot"
	heldOutside = "edição fora das pastas de trabalho"
)

// guestNote is what another person's request may read in the profile itself.
var guestNote = regexp.MustCompile(`^[A-Z_]+\.md$`)

// guestClosed reports a file of the profile that is not part of this request.
func guestClosed(root string, job int64, file string) bool {
	file, realRoot := RealPath(file), RealPath(root)
	for _, dir := range []string{filepath.Join(realRoot, "files"), filepath.Join(RealPath(engine.Dir(root)), "files")} {
		if rel, err := filepath.Rel(dir, file); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, "../") {
			return strings.Split(rel, "/")[0] != fmt.Sprint(job)
		}
	}
	return protectedPath(root, file) && !guestNote.MatchString(strings.TrimPrefix(file, realRoot+"/"))
}

// deepRead opens whole folders. A plain listing shows only names.
var deepRead = regexp.MustCompile(`(^|[\s;|&(\x60])(rg|ag|ack|tar|zip|rsync|ditto|[ef]?grep\s[^;|&\n]*(-[a-zA-Z]*[rR][a-zA-Z]*|--recursive|--dereference-recursive)|cp\s[^;|&\n]*-[a-zA-Z]*[rRa][a-zA-Z]*|find\s[^;|&\n]*(-exec|-ok)|xargs)([\s;|&)]|$)`)

// Private reports whether an action of another person's request names the
// private files of the profile, or searches a folder that contains them.
func Private(root string, job int64, method string, p Event) bool {
	closed := func(f string) bool { return guestClosed(root, job, f) }
	holds := func(dir string) bool {
		if holdsProfile(RealPath(root), RealPath(dir)) {
			return true
		}
		return closed(filepath.Join(dir, "x")) || RealPath(dir) == RealPath(filepath.Join(engine.Dir(root), "files"))
	}
	if method == engine.ClaudeTool && p.Str("tool_name") != "Bash" {
		in := base.Map(p["input"])
		switch p.Str("tool_name") {
		case "Read", "Edit", "Write", "NotebookEdit":
			return closed(resolve(root, in.Str("file_path")+in.Str("notebook_path")))
		case "Grep":
			dir := resolve(root, in.Str("path"))
			return holds(dir) || closed(dir)
		}
		return false
	}
	command := Command(method, p)
	if command == "" {
		return false
	}
	cwd := p.Str("cwd")
	if cwd == "" {
		return true
	}
	deep := deepRead.MatchString(command)
	named := false
	if eachPath(cwd, command, func(f string, info os.FileInfo) bool {
		named = true
		if info.IsDir() {
			return deep && holds(f)
		}
		return closed(f)
	}) {
		return true
	}
	if !deep || named {
		return false
	}
	// Without a path, the search starts in the current folder.
	if m := leadingCd.FindStringSubmatch(command); m != nil {
		cwd = resolve(cwd, m[1])
	}
	return holds(cwd)
}

// HeldForGuest lists why an action asks the owner in the request of someone who
// may implement. It is the rule of a released conversation, without connectors
// and with files edited only in work copies.
func HeldForGuest(root string, job int64, method string, p Event) []string {
	if Private(root, job, method, p) {
		return []string{heldPrivate}
	}
	if held := Held(root, method, p); len(held) > 0 {
		return held
	}
	var files []string
	if method == engine.CodexFile {
		for _, c := range base.Items(p["changes"]) {
			files = append(files, c.Str("path"))
		}
	} else if method == engine.ClaudeTool {
		name, in := p.Str("tool_name"), base.Map(p["input"])
		if strings.HasPrefix(name, "mcp__") {
			// Connectors use the owner's accounts.
			return []string{heldTool}
		}
		if base.In(name, "Edit", "Write", "NotebookEdit") {
			files = append(files, in.Str("file_path")+in.Str("notebook_path"))
		}
	}
	for _, f := range files {
		f = RealPath(resolve(root, f))
		if !inScratch(root, f) || guestClosed(root, job, f) {
			return []string{heldOutside}
		}
	}
	return nil
}
