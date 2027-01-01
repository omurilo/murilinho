package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"murilinho/internal/base"
)

// Permission modes apply only to requests authenticated as the owner. Guest,
// background and read-only runs never reach them.
const (
	modeAsk   = "perguntar"
	modeRisk  = "perigoso"
	modeAdmin = "admin"
)

var permissionCmd = regexp.MustCompile(`^permiss[aã]o(?: (status|perguntar|perigoso|admin|god|god mode))?$`)

func permissionLabel(mode string) string {
	return map[string]string{
		modeAsk:   "perguntar · pede aprovação para cada ferramenta que o motor submeter",
		modeRisk:  "perigoso · leituras passam e o restante pede aprovação, até você liberar a conversa",
		modeAdmin: "admin (god mode) · executa sem perguntar",
	}[mode]
}
func canonicalMode(v string) string {
	switch v {
	case "god", "god mode":
		return modeAdmin
	case modeAsk, modeAdmin:
		return v
	}
	return modeRisk
}
func permissionMode(db *sql.DB) string {
	var v string
	if db.QueryRow("SELECT value FROM config WHERE key='permission_mode'").Scan(&v) != nil {
		return modeRisk
	}
	return canonicalMode(v)
}
func setPermission(tx *sql.Tx, v string) (string, error) {
	if v != "" && v != "status" {
		if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('permission_mode',?)", canonicalMode(v)); err != nil {
			return "", err
		}
	}
	return "Permissão: " + permissionLabel(canonicalMode(getConf(tx, "permission_mode", modeRisk))), nil
}

// Ask rules take precedence over allow rules inherited from the user's own
// Claude settings, so every decision reaches the controller in every mode.
var claudeAskSettings = base.JSON(Event{"permissions": Event{"ask": []string{"Bash", "Read", "Edit", "Write", "NotebookEdit", "Glob", "Grep", "WebFetch", "WebSearch", "Skill", "Agent", "mcp__*"}}})

func autoApproved(mode, root, method string, p Event) bool {
	switch mode {
	case modeAdmin:
		return true
	case modeAsk:
		return false
	}
	switch method {
	case claudeTool:
		return readOnlyTool(root, p.Str("tool_name"), base.Map(p["input"]))
	case codexCommand:
		return !p.Has("additionalPermissions") && !p.Has("networkApprovalContext") && readOnlyShell(root, p.Str("cwd"), shellBody(p.Str("command")))
	}
	return false
}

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

func readOnlyTool(root, name string, in Event) bool {
	switch name {
	case "Read":
		return in.Str("file_path") != "" && !secretPath.MatchString(in.Str("file_path"))
	case "Glob", "LS", "TodoWrite", "WebSearch", "BashOutput", "TaskOutput", "ToolSearch", "Skill", "Agent", "Task":
		// Tools used inside a skill or subagent are submitted separately.
		return true
	case "Grep":
		target := resolve(root, in.Str("path"))
		if secretPath.MatchString(target) || secretPath.MatchString(in.Str("glob")) {
			return false
		}
		return in.Str("output_mode") != "content" || !holdsProfile(root, target)
	case "Bash":
		return !in.Has("dangerouslyDisableSandbox") && !in.Has("run_in_background") && readOnlyShell(root, root, in.Str("command"))
	}
	if strings.HasPrefix(name, "mcp__") {
		return readOnlyMCP(name[strings.LastIndex(name, "__")+2:])
	}
	return false
}

func readOnlyMCP(name string) bool {
	read := false
	for _, word := range strings.Split(strings.ToLower(name), "_") {
		switch word {
		case "read", "list", "get", "search", "view", "describe", "whoami", "find":
			read = true
		case "status", "slack", "clickup", "db", "page", "text", "file", "files", "thread", "channel", "channels", "user", "users", "profile", "task", "tasks", "canvas", "public", "and", "private", "members", "reactions", "todos", "comments", "comment", "asset", "assets", "artifact", "artifacts", "meeting", "meetings", "transcript", "bindings", "emojis", "types", "type", "messages", "network", "console", "requests", "tabs", "context", "mcp", "action", "items", "resource", "resources", "issue", "issues", "pull", "request", "query":
		default:
			return false
		}
	}
	return read
}

type shellWord struct {
	text       string
	glob, bare bool
}

// quietRedirect measures a redirection that only discards or merges output.
// Anything else after '>' is a write.
func quietRedirect(r []rune) int {
	m := quietOutput.FindString(string(r[:min(len(r), 24)]))
	if n := len(m); n > 0 && (n == len(r) || strings.ContainsRune(" \t\n;|&", r[n])) {
		return n
	}
	return 0
}

var quietOutput = regexp.MustCompile(`^>(&[12]|[ \t]*/dev/null)`)

// shellCommands accepts a small literal subset of shell. Expansion, writes,
// background jobs, subshells and escapes are rejected instead of interpreted.
func shellCommands(s string) ([][]shellWord, bool) {
	var out [][]shellWord
	var cmd []shellWord
	var w shellWord
	var quote rune
	started, quoted := false, false
	word := func() {
		if started {
			cmd = append(cmd, w)
		}
		w, started, quoted = shellWord{}, false, false
	}
	end := func() bool {
		word()
		if len(cmd) == 0 {
			return false
		}
		out = append(out, cmd)
		cmd = nil
		return true
	}
	r := []rune(s)
	for i := 0; i < len(r); i++ {
		c := r[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			// An escaped quote, dollar or backslash inside double quotes is literal.
			if quote == '"' && c == '\\' && i+1 < len(r) && strings.ContainsRune("\"\\$`", r[i+1]) {
				i++
				w.text += string(r[i])
				continue
			}
			if quote == '"' && (strings.ContainsRune("$`!", c) || c == '\\' && (i+1 == len(r) || strings.ContainsRune("\"\\\n", r[i+1]))) {
				return nil, false
			}
			w.text += string(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote, started, quoted = c, true, true
		case ' ', '\t':
			word()
		case '\n':
			if word(); len(cmd) > 0 {
				end()
			}
		case ';':
			if !end() {
				return nil, false
			}
		case '|', '&':
			double := i+1 < len(r) && r[i+1] == c
			if c == '&' && !double || !end() {
				return nil, false
			}
			if double {
				i++
			}
		case '>':
			skip := quietRedirect(r[i:])
			if skip == 0 || started && (quoted || w.text != "1" && w.text != "2") {
				return nil, false
			}
			w, started = shellWord{}, false
			i += skip - 1
		case '$', '`', '\\', '<', '(', ')', '{', '}', '#', '!':
			return nil, false
		default:
			if strings.ContainsRune("*?[", c) {
				w.glob = true
			}
			w.text += string(c)
			started = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	word()
	if len(cmd) > 0 {
		out = append(out, cmd)
	}
	return out, len(out) > 0
}

func readOnlyShell(root, dir, raw string) bool {
	if dir == "" || sensitiveCommand.MatchString(raw) {
		return false
	}
	cmds, ok := shellCommands(raw)
	if !ok {
		return false
	}
	moved := false
	for _, cmd := range cmds {
		cmd = unwrap(cmd)
		name := cmd[0].text
		args := make([]string, 0, len(cmd))
		if cmd[0].glob {
			return false
		}
		for _, w := range cmd[1:] {
			// Also inspect values attached to options, such as --file=path.
			if secretPath.MatchString(w.text) || secretPath.MatchString(w.text[strings.LastIndexAny(w.text, "=:")+1:]) {
				return false
			}
			if w.glob && !safeGlob(dir, w.text) {
				return false
			}
			args = append(args, w.text)
		}
		if name == "cd" {
			if len(args) != 1 || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "~") && !strings.HasPrefix(args[0], "~/") {
				return false
			}
			dir, moved = resolve(dir, args[0]), true
			continue
		}
		if self, err := os.Executable(); err == nil && name == self || name == "./murilinho" && !moved && filepath.Clean(dir) == filepath.Clean(root) {
			if !panelIn(strings.Join(args, " "), "status", "audit", "version", "remoto status", "permissao status", "motor status", "--help", "help", "remoto --help", "remote status", "permission status", "engine status", "remote --help", "monitor", "automation", "approval-ttl status") {
				return false
			}
			continue
		}
		if name == "./start.sh" && !moved && filepath.Clean(dir) == filepath.Clean(root) && strings.Join(args, " ") == "status" {
			continue
		}
		if !readOnlyProgram(root, dir, name, args) {
			return false
		}
	}
	return true
}

// safeGlob checks what the pattern matches now. A match on a credential asks.
func safeGlob(dir, pattern string) bool {
	if strings.HasPrefix(pattern, "-") {
		return true
	}
	matches, err := filepath.Glob(resolve(dir, pattern))
	if err != nil || len(matches) == 0 {
		return false
	}
	for _, m := range matches {
		if secretPath.MatchString(m) {
			return false
		}
	}
	return true
}

var sedPrint = regexp.MustCompile(`^[0-9]+(,([0-9]+|\$))?p(;[0-9]+(,([0-9]+|\$))?p)*$`)
var codeOnly = regexp.MustCompile(`^--include=\*\.(go|py|sh|md|ts|tsx|js|jsx|tf|html|css|sql|rs|java|rb)$`)

// searchTargets drops option values, which are not paths.
func searchTargets(args []string) (out []string, pattern, known bool) {
	known = true
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case panelIn(a, "-m", "-A", "-B", "-C", "-g", "-t", "-T", "-d"):
			i++
		case a == "-e":
			pattern = true
			i++
		case strings.HasPrefix(a, "--regexp="):
			pattern = true
		case strings.HasPrefix(a, "--") && !strings.Contains(a, "="):
			known = known && panelIn(a, "--recursive", "--files-with-matches", "--line-number", "--ignore-case", "--count", "--no-heading", "--hidden", "--color")
		case strings.HasPrefix(a, "-"):
			if strings.HasSuffix(a, "e") && !strings.HasPrefix(a, "--") {
				pattern = true
				i++
			}
		default:
			out = append(out, a)
		}
	}
	return
}
func anyPrefix(args []string, prefixes ...string) bool {
	for _, a := range args {
		for _, p := range prefixes {
			if strings.HasPrefix(a, p) {
				return true
			}
		}
	}
	return false
}
func positional(args []string) (out []string) {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			out = append(out, a)
		}
	}
	return
}

// shortFlag reports grouped short options, for example r in -nr.
func shortFlag(args []string, letters string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], letters) {
			return true
		}
	}
	return false
}

func readOnlyProgram(root, dir, name string, args []string) bool {
	pos := positional(args)
	first, second := "", ""
	if len(pos) > 0 {
		first = pos[0]
	}
	if len(pos) > 1 {
		second = pos[1]
	}
	switch name {
	case "ls", "cat", "head", "tail", "wc", "nl", "pwd", "echo", "basename", "dirname", "realpath", "readlink", "which", "whoami", "id", "uname", "uptime", "cut", "tr", "comm", "diff", "cmp", "md5", "shasum", "stat", "file", "du", "df", "true", "false", "pgrep":
		return !anyPrefix(args, "--output") && !(name == "file" && shortFlag(args, "C"))
	case "seq", "test", "column", "paste", "fold", "rev", "sha256sum", "md5sum":
		return !anyPrefix(args, "--output")
	case "printf":
		// The option -v would set a variable, PATH included.
		return len(args) > 0 && !strings.HasPrefix(args[0], "-")
	case "sleep":
		return len(args) == 1 && shortSleep.MatchString(args[0])
	case "awk":
		return readOnlyAwk(args)
	case "gofmt":
		return len(args) > 0 && onlyFlags(args, "-l", "-d", "-e", "-s")
	case "lsof":
		return !shortFlag(args, "D")
	case "helm":
		return helmReads(args)
	case "sed":
		return readOnlySed(args) || len(args) >= 2 && args[0] == "-n" && sedPrint.MatchString(args[1]) && len(positional(args[2:])) == len(args)-2
	case "date":
		return len(args) == 0 || len(args) == 1 && (strings.HasPrefix(args[0], "+") || args[0] == "-u")
	case "ps":
		return len(args) == 0 || len(args) == 1 && panelIn(args[0], "aux", "-ef", "-A")
	case "sort":
		return !shortFlag(args, "oT") && !anyPrefix(args, "--")
	case "uniq":
		return len(pos) <= 1
	case "jq":
		for _, a := range args {
			if strings.Contains(strings.ToLower(a), "env") {
				return false
			}
		}
		return true
	case "grep", "egrep", "fgrep", "rg":
		if anyPrefix(args, "--pre", "--hostname-bin", "--search-zip", "--file") || shortFlag(args, "f") || name == "rg" && shortFlag(args, "z") {
			return false
		}
		if name != "rg" && !shortFlag(args, "rR") && !anyPrefix(args, "--recursive", "--dereference-recursive", "--directories") && !shortFlag(args, "d") {
			return true
		}
		// A recursive search from the profile would reach its token files.
		targets, hasPattern, known := searchTargets(args)
		if !hasPattern && len(targets) > 0 {
			targets = targets[1:]
		}
		if !known && holdsProfile(root, dir) {
			return false
		}
		// File names alone, or source files alone, do not expose the tokens.
		if name != "rg" && known {
			onlyCode := false
			for _, a := range args {
				if strings.HasPrefix(a, "--include") {
					if onlyCode = codeOnly.MatchString(a); !onlyCode {
						break
					}
				}
			}
			if onlyCode || shortFlag(args, "l") {
				return true
			}
		}
		if len(targets) == 0 {
			return !holdsProfile(root, dir)
		}
		for _, t := range targets {
			if strings.HasPrefix(t, "~") && !strings.HasPrefix(t, "~/") || holdsProfile(root, resolve(dir, t)) {
				return false
			}
		}
		return true
	case "find":
		return !anyPrefix(args, "-delete", "-exec", "-ok", "-fprint", "-fls")
	case "git":
		return readOnlyGit(args)
	case "go":
		return panelIn(first, "version")
	case "node", "npm", "terraform", "tofu", "python3", "claude", "codex":
		return len(args) == 1 && panelIn(args[0], "--version", "version")
	case "kubectl":
		return readOnlyKubectl(args)
	case "docker":
		return panelIn(first, "ps", "images")
	case "gh":
		if !jqReads(args) {
			return false
		}
		if len(args) > 1 && args[0] == "api" {
			return readOnlyAPI(name, args[1:])
		}
		return !anyPrefix(args, "-w", "--web") && (first == "run" && second == "watch" || panelIn(first, "pr", "issue", "run", "release", "repo", "workflow") && panelIn(second, "view", "list", "diff", "checks", "status") || first == "search")
	case "glab":
		if len(args) > 1 && args[0] == "api" {
			return readOnlyAPI(name, args[1:])
		}
		return !anyPrefix(args, "-w", "--web") && panelIn(first, "mr", "issue", "ci") && panelIn(second, "view", "list", "diff", "status")
	case "aws":
		if anyPrefix(args, "--endpoint", "--cli-", "--no-verify") {
			return false
		}
		return len(args) > 1 && !strings.HasPrefix(args[0], "-") && (args[0] == "s3" && args[1] == "ls" || args[0]+" "+args[1] == "sts get-caller-identity" || !panelIn(args[0], "ssm", "secretsmanager", "lambda") && (strings.HasPrefix(args[1], "describe-") || strings.HasPrefix(args[1], "list-")))
	}
	return false
}

func readOnlyGit(args []string) bool {
	if len(args) > 2 && args[0] == "-C" {
		args = args[2:]
	}
	if len(args) == 0 || anyPrefix(args[1:], "--output", "--ext-diff", "--textconv", "--open-files", "-O") {
		return false
	}
	rest := args[1:]
	switch args[0] {
	case "status", "log", "show", "diff", "blame", "ls-files", "ls-tree", "rev-parse", "rev-list", "describe", "shortlog", "merge-base":
		return true
	case "grep":
		return gitGrep(rest)
	case "cat-file":
		return len(rest) == 2 && panelIn(rest[0], "-p", "-t", "-s", "-e")
	case "show-ref", "for-each-ref", "cherry", "check-ignore":
		return true
	case "ls-remote":
		pos := positional(rest)
		return len(pos) > 0 && panelIn(pos[0], "origin", "upstream") && onlyFlags(rest, "-h", "-t", "-q", "--heads", "--tags", "--refs", "--symref")
	case "branch":
		for _, a := range rest {
			if !panelIn(a, "-a", "-r", "-v", "-vv", "--list", "--show-current", "--all", "--remotes") {
				return false
			}
		}
		return true
	case "remote":
		return len(rest) == 0 || len(rest) == 1 && rest[0] == "-v"
	case "tag":
		return len(rest) == 0 || panelIn(rest[0], "-l", "--list")
	case "fetch":
		// Only updates remote-tracking references of a known remote.
		return plainFetch(rest)
	case "stash", "worktree":
		return len(rest) == 1 && rest[0] == "list" || len(rest) == 2 && rest[0] == "list" && rest[1] == "--porcelain"
	}
	return false
}

var fetchRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

func plainFetch(args []string) bool {
	remote := false
	for _, a := range args {
		switch {
		case panelIn(a, "-q", "--quiet", "--no-tags"):
		case strings.HasPrefix(a, "-"):
			return false
		case !remote:
			if remote = panelIn(a, "origin", "upstream"); !remote {
				return false
			}
		case !fetchRef.MatchString(a):
			return false
		}
	}
	return true
}

func readOnlyKubectl(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if panelIn(a, "-n", "--namespace", "--context") {
			i++
			continue
		}
		if anyPrefix([]string{a}, "--namespace=", "--context=") {
			continue
		}
		rest := args[i+1:]
		if anyPrefix(rest, "--raw", "--kubeconfig", "--token", "--server", "-s", "--as") {
			return false
		}
		for _, v := range rest {
			if v == "all" || strings.Contains(strings.ToLower(v), "secret") {
				return false
			}
		}
		if a == "config" {
			return len(rest) == 1 && panelIn(rest[0], "get-contexts", "current-context", "get-clusters")
		}
		if len(rest) > 0 && a == "rollout" {
			return panelIn(rest[0], "status", "history")
		}
		if len(rest) > 1 && a == "argo" && rest[0] == "rollouts" {
			return panelIn(rest[1], "get", "list", "status", "version")
		}
		if len(rest) > 1 && a == "auth" {
			return rest[0] == "can-i"
		}
		return panelIn(a, "get", "describe", "logs", "top", "version", "explain", "api-resources", "wait")
	}
	return false
}

const nativeLimit = 12000
const nativePreview = 600

var maskedSpan = regexp.MustCompile(`(?:` + panelSensitive.String() + `)\s*[^\s"',;]*`)
var secretKey = regexp.MustCompile(`(?i)(token|secret|credential|password|passwd|senha|api[_-]?key|private[_-]?key|authorization|cookie)`)
var plainID = regexp.MustCompile(`^(?:[0-9a-f]{7,40}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)

// A slash also occurs in encoded keys. Mixed case with digits stays hidden.
func pathLike(v string) bool {
	return strings.Contains(v, "/") && !strings.ContainsAny(v, "+=") && (v == strings.ToLower(v) || !panelDigit.MatchString(v))
}
func maskText(s string) (string, bool) {
	if strings.Contains(s, "PRIVATE KEY") {
		return "[oculto]", true
	}
	out := maskedSpan.ReplaceAllString(s, "[oculto]")
	out = panelOpaque.ReplaceAllStringFunc(out, func(v string) string {
		if plainID.MatchString(v) || pathLike(v) || len(v) < 48 && !(panelDigit.MatchString(v) && panelAlpha.MatchString(v)) {
			return v
		}
		return "[oculto]"
	})
	return out, out != s
}

// maskValue prepares what the owner sees. The provider always receives the
// original arguments, so any difference must be visible in the label.
func maskValue(key string, v any, limit int) (any, bool) {
	switch x := v.(type) {
	case nil, bool, float64, int, json.Number:
		return x, false
	case string:
		if secretKey.MatchString(key) && x != "" {
			return "[oculto]", true
		}
		out, hidden := maskText(x)
		if n := utf8.RuneCountInString(out); limit > 0 && n > limit {
			out = string([]rune(out)[:limit]) + fmt.Sprintf("… [+%d caracteres]", n-limit)
			hidden = true
		}
		return out, hidden
	case []any:
		out, hidden := make([]any, len(x)), false
		for i := range x {
			var h bool
			out[i], h = maskValue(key, x[i], limit)
			hidden = hidden || h
		}
		return out, hidden
	case []Event:
		out := make([]any, len(x))
		for i := range x {
			out[i] = x[i]
		}
		return maskValue(key, out, limit)
	}
	m := base.Map(v)
	if m == nil {
		return "[oculto]", true
	}
	out, hidden := Event{}, false
	for k, sub := range m {
		val, h := maskValue(k, sub, limit)
		out[k] = val
		hidden = hidden || h
	}
	return out, hidden
}

func touchesSecret(detail Event) bool {
	in := base.Map(detail["input"])
	for _, c := range base.Items(detail["changes"]) {
		if secretPath.MatchString(c.Str("path")) {
			return true
		}
	}
	for _, v := range []string{detail.Str("command"), in.Str("command")} {
		if sensitiveCommand.MatchString(v) {
			return true
		}
	}
	return in.Str("file_path") != "" && secretPath.MatchString(path.Clean(in.Str("file_path")))
}
