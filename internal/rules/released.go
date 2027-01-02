package rules

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

// Held lists why an action asks in a released conversation. Empty means that
// it is ordinary work.
func Held(root, method string, p Event) []string {
	free := func(ok bool, why string) []string {
		if ok {
			return nil
		}
		return []string{why}
	}
	switch method {
	case engine.CodexFile:
		changes := base.Items(p["changes"])
		for _, c := range changes {
			if c.Str("path") == "" || !freePath(root, resolve(root, c.Str("path"))) {
				return []string{HeldBot}
			}
		}
		return free(len(changes) > 0 && !p.Has("grantRoot"), heldTool)
	case engine.CodexCommand:
		if p.Has("additionalPermissions") || p.Has("networkApprovalContext") {
			return []string{heldTool}
		}
		return commandHeld(root, method, p)
	case engine.ClaudeTool:
		in := base.Map(p["input"])
		switch p.Str("tool_name") {
		case "Edit", "Write", "NotebookEdit":
			file := in.Str("file_path") + in.Str("notebook_path")
			return free(file != "" && freePath(root, resolve(root, file)), HeldBot)
		case "Read":
			file := in.Str("file_path")
			return free(file != "" && !secretPlace(resolve(root, file)), HeldSecret)
		case "Grep":
			dir := resolve(root, in.Str("path"))
			return free(!secretPlace(dir) && !holdsProfile(RealPath(root), RealPath(dir)) && !secretPath.MatchString(in.Str("glob")), HeldSecret)
		case "Bash":
			if in.Has("dangerouslyDisableSandbox") {
				return []string{heldTool}
			}
			return commandHeld(root, method, p)
		}
		if p.Str("tool_name") == "WebFetch" {
			return []string{HeldSite}
		}
		return free(freeConnector(p.Str("tool_name")), heldTool)
	}
	return []string{heldTool}
}

func commandHeld(root, method string, p Event) (held []string) {
	command, cwd := Command(method, p), p.Str("cwd")
	if label, _ := Describe(method, p); label == "" || command == "" {
		return []string{heldTool}
	}
	command = dropOwnReads(root, cwd, command)
	command = dropReads(command)
	hard := hardSecret.MatchString(dropFileText(command)) || codeToken.MatchString(command)
	command = dropTokenWord(command)
	text := memoryNote.ReplaceAllString(dropFileText(command), "note$1")
	add := func(why string) {
		if !base.In(why, held...) {
			held = append(held, why)
		}
	}
	if hard || exposesSecret(cwd, command) {
		add(HeldSecret)
	}
	if touchesOwn(root, cwd, text) {
		add(HeldBot)
	}
	reach := workReach(root, cwd, localRender(strings.ReplaceAll(text, "\\\n", " ")))
	for _, r := range heldRules {
		if r.MatchString(reach) {
			add(r.why)
		}
	}
	for _, why := range clusterReach(reach) {
		add(why)
	}
	for _, why := range scriptHeld(cwd, command) {
		add(why)
	}
	return held
}

// localTool matches the subcommands of deploy tools that only read local files.
var localTool = regexp.MustCompile(`\b(helm\s+(?:template|lint)|(?:terraform|tofu)(?:\s+-chdir=[\w./-]+)?\s+(?:fmt|validate|version)|(?:terraform|tofu|flashctl|vault|argocd)(?:[ \t]+[\w-]+)*[ \t]+(?:--help|--version|-h)|flashctl[ \t]+(?:version|whoami))\b`)

// An API call that states GET only reads, even when it sends fields.
var (
	apiCall   = regexp.MustCompile(`(^|[\s;|&(\x60"'])(?:gh|glab)[ \t]+api\b(?:"[^"]*"|'[^']*'|[^;|&\n"'])*`)
	apiMethod = regexp.MustCompile(`\s(?:-X|--method)`)
	apiGet    = regexp.MustCompile(`\s(?:-X|--method)[ =]?GET(\s|$)`)
)

// localRender renames those subcommands, so that the rules below see only the
// ones that reach a cluster. The arguments stay and are still judged.
func localRender(text string) string {
	// These options run another program or talk to the cluster.
	if strings.Contains(text, "--post-renderer") || strings.Contains(text, "--validate") {
		return text
	}
	text = apiCall.ReplaceAllStringFunc(text, func(s string) string {
		if len(apiMethod.FindAllString(s, 2)) == 1 && apiGet.MatchString(s) && !strings.Contains(s, "graphql") {
			return apiCall.ReplaceAllString(s, "${1}api-read ")
		}
		return s
	})
	return localTool.ReplaceAllString(text, "local-$1")
}

// These reach beyond local work or cannot be undone.
var heldRules = []heldRule{
	{regexp.MustCompile(`(^|[\s;|&(\x60"'])git(["']?[\s,]+["']?-C[\s,"']+\S+|\s+-\S+)*["']?[\s,]+["']?(push|config|clean|filter-branch|update-ref|send-email)([\s;|&)"']|$)`), heldGit},
	{regexp.MustCompile(`git\s[^;|&\n]*reset\s[^;|&\n]*--hard`), heldDelete},
	{regexp.MustCompile(`(^|[\s;|&(\x60])rm\s+(-\S+\s+)*(-[a-zA-Z]*[rR]|--recursive)|rmtree\(`), heldDelete},
	{regexp.MustCompile(`(^|[\n;|&(\x60]|\b(sudo|xargs|then|do|else|exec|env|time|nohup)\s)\s*(sudo|dd|ssh|scp|sftp|rsync|eval|launchctl|crontab|security|terraform|tofu|flashctl|vault|argocd|psql|mongosh|redis-cli)\s`), heldDeploy},
	{regexp.MustCompile(`(^|[\s;|&(\x60])(curl|wget|http)\b[^;|&\n]*\s(-[a-zA-Z]*(X|d|F|T)|--(request|data\S*|json|form\S*|upload-file|post-\S+))`), heldSend},
	{regexp.MustCompile(`(^|[\s;|&(\x60])aws\s([^;|&\n]*\s)?((create|delete|put|update|modify|terminate|start|stop|run|attach|detach|remove|set|send|publish|invoke|reboot|restore|enable|disable|register|deregister)[a-z-]*|s3\s+(cp|mv|rm|sync))(\s|$)`), heldCloud},
	{regexp.MustCompile(`(^|[\s;|&(\x60])gcloud\s([^;|&\n]*\s)?(deploy|create|delete|update|set|add-\S+|remove-\S+|start|stop|submit|apply)(\s|$)`), heldCloud},
	{regexp.MustCompile(`(^|[\s;|&(\x60])(docker|podman|npm|pnpm|yarn|cargo|gem|twine)\s([^;|&\n]*\s)?(push|publish|upload)(\s|$)`), heldCloud},
	{regexp.MustCompile(`(?i)(^|[\s;|&(\x60])((make|just|task|npm|pnpm|yarn)\s([^;|&\n]*\s)?\S*(deploy|release|publish)|\S*(deploy|release|publish)[^\s/]*\.(sh|py))`), heldDeploy},
	{regexp.MustCompile(`\b(kill|pkill|killall)\b[^;|&\n]*murilinho`), HeldBot},
	{remoteChange, heldRemote},
	{apiChange, heldRemote},
	{messageCall, heldSend},
	{recording, heldRecord},
	{panelLogin, HeldBot},
}

// Files that change what the agent may do, or that run by themselves. A field
// such as .Values.profile in a template is not the shell's .profile.
var protectedName = regexp.MustCompile(`(automation\.json|engine\.sqlite3|\.claude(/|\.json)|\.codex/|LaunchAgents|LaunchDaemons|\.config/(systemd|autostart|environment\.d)/|(^|[^\w)\]}?])\.((zshrc|zshenv|zprofile|bashrc|bash_profile|gitconfig)\b|profile($|[^\w.]))|\.git/(hooks|config)|(^|[\s"'=>])/(etc|System|Library|usr)/)`)

var sourceFile = regexp.MustCompile(`(?i)\.(go|ts|tsx|js|jsx|mjs|cjs|py|rb|rs|java|kt|swift|c|h|cpp|cs|php|md|mdx|css|scss|html|proto|graphql|sql)$`)

// A shell script counts as source only in a folder made for scripts: elsewhere
// a name such as token.sh often holds the value itself.
var projectScript = regexp.MustCompile(`(^|/)(ci|scripts?|hack)/[^/]+-[^/]+\.sh$`)

// An ExternalSecret manifest names where a secret lives, not its value.
var secretReference = regexp.MustCompile(`(?i)^external-?secrets?\.ya?ml$`)

// A log in a temporary folder is named after the work, not after its content.
var workLog = regexp.MustCompile(`(^|/)tmp/([^/]+/)*[^/]+-[^/]+\.log$`)

var secretFolder = regexp.MustCompile(`(?i)(^|/)\.?(tokens?|secrets?|credentials?|passwords?|senhas?)/`)

var templateFile = regexp.MustCompile(`(?i)\.(ya?ml|tpl|tmpl|tf)$`)

// hardSecret names places and commands that hand out credentials. The words
// "token" and "credentials" alone are ordinary text in source code.
var hardSecret = regexp.MustCompile(`(?i)((^|[\s/'"=<])\.env(rc|\.[\w.-]+)?($|[\s'"/;|&)])|\.npmrc|\.netrc|\.pgpass|\.vault-token|auth\.json|\.ssh/|\.aws/|\.kube/|\.gnupg/|\.docker/|\b(app_token|bot_token|printenv)\b|(^|[;|&\n]|\$\()\s*(env|set|export)\s*($|[|;&)\n])|vault\s+(read|kv|token|login)|security\s+(find|dump)-|aws\s+configure\s+(get|export)|\bauth\s+(token|print-)|get-secret-value|get-login-password|kubectl[^;|&\n]*\ssecrets?\b|(print|log|echo|write|dump)[^\n]{0,60}(os\.environ|process\.env)|/proc/[^\s]*environ|cua\.|getAXState|domSnapshot|\.screenshot\(|getScreenshot|emitImage|emitAudio)`)

// exposesSecret looks at what the command opens, not at the words it writes.
func exposesSecret(cwd, command string) bool {
	text := dropFileText(command)
	if hardSecret.MatchString(text) {
		return true
	}
	for _, w := range commandWords(text) {
		if strings.Contains(w, "$") && secretFile(w) {
			return true
		}
	}
	return eachFile(cwd, text, secretFile)
}

// OpensSecret is the credential check of an action the owner released.
func OpensSecret(method string, p Event) bool {
	in := base.Map(p["input"])
	for _, c := range base.Items(p["changes"]) {
		if secretFile(c.Str("path")) {
			return true
		}
	}
	if f := in.Str("file_path"); f != "" && secretFile(filepath.Clean(f)) {
		return true
	}
	command := Command(method, p)
	if command == "" {
		command = in.Str("command") + p.Str("command")
	}
	return command != "" && exposesSecret(p.Str("cwd"), command)
}

func commandWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" \t\r\n\"'`=:;|&()<>,{}@[]", r) })
}

var leadingCd = regexp.MustCompile(`^\s*cd\s+["']?([^\s"';&|]+)["']?\s*(&&|;|\n)`)
var anyCd = regexp.MustCompile(`(?:^|[\s;&|(])cd\s+["']?([^\s"';&|)]+)`)

var quotedText = regexp.MustCompile(`(?s)'[^']*'|"[^"]*"`)

// searchFilter limits a search by extension. It is not expanded by the shell.
var searchFilter = regexp.MustCompile(`\s--(include|exclude|glob)=["']?\*\.\w+["']?`)

// eachFile reports whether any existing file or folder named in the command
// satisfies the test.
func eachFile(cwd, text string, test func(string) bool) bool {
	return cwd == "" || eachPath(cwd, text, func(f string, info os.FileInfo) bool {
		return (!info.IsDir() || secretFolder.MatchString(f+"/")) && test(asFolder(f, info))
	})
}

// eachPath is eachFile for every existing file and folder.
func eachPath(cwd, text string, test func(string, os.FileInfo) bool) bool {
	dirs := []string{cwd}
	if m := leadingCd.FindStringSubmatch(text); m != nil {
		dirs[0] = resolve(cwd, m[1])
	}
	for _, m := range anyCd.FindAllStringSubmatch(text, 32) {
		dirs = append(dirs, resolve(dirs[len(dirs)-1], m[1]))
	}
	text = searchFilter.ReplaceAllString(text, " ")
	words := commandWords(text)
	plain := len(words)
	// The shell expands patterns only outside quotes and heredocs.
	for _, w := range commandWords(quotedText.ReplaceAllString(dropBodies(text, anyHeredoc), " ")) {
		if strings.ContainsAny(w, "*?") {
			words = append(words, w)
		}
	}
	for i, w := range words {
		for _, dir := range dirs {
			file := resolve(dir, w)
			matches := []string{file}
			if i >= plain {
				matches, _ = filepath.Glob(file)
			}
			for _, f := range matches {
				if info, err := os.Stat(f); err == nil && test(f, info) {
					return true
				}
			}
		}
	}
	return false
}

func asFolder(f string, info os.FileInfo) string {
	if info.IsDir() {
		return f + "/"
	}
	return f
}
