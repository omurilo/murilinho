package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// A conversation release spares the owner from approving each edit of a long
// task. It covers local work only, ends by itself and can be ended at any time.
const (
	talkSource = "slack-talk"
	talkHours  = 12
)

var talkCmd = regexp.MustCompile(`^(?:liberar|libera[cç][aã]o)(?: (conversa|status|encerrar))?$`)

func talkUntil(q interface {
	QueryRow(string, ...any) *sql.Row
}, conversation string) float64 {
	var until float64
	if conversation == "" || q.QueryRow("SELECT until FROM conversation_grants WHERE conversation=? AND until>?", conversation, panelNow()).Scan(&until) != nil {
		return 0
	}
	return until
}

func releaseTalk(tx *sql.Tx, conversation string) (float64, error) {
	until := panelNow() + talkHours*3600
	_, err := tx.Exec("INSERT OR REPLACE INTO conversation_grants(conversation,created,until) VALUES(?,?,?)", conversation, panelNow(), until)
	return until, err
}

func talkClock(until float64) string { return time.Unix(int64(until), 0).Format("02/01 15:04") }

func talkCommand(tx *sql.Tx, id int64, e Event, v string) (string, error) {
	key := e.conversation()
	if v == "conversa" || v == "encerrar" {
		if !slackOwnerRequest(e) || !ownerHome(e.str("channel")) || e.has("files") || e.has("attachments") || e.has("subtype") || e.has("edited") || e.has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		if e.str("thread_ts") == "" {
			return "Envie dentro da thread do pedido. A liberação vale só para ela.", nil
		}
	}
	switch v {
	case "conversa":
		until, err := releaseTalk(tx, key)
		if err != nil {
			return "", err
		}
		out := "Conversa liberada até " + talkClock(until) + ". Edições e comandos locais rodam sem perguntar. Push, deploy, mensagens, credenciais e outras ações externas continuam perguntando. Para parar: liberar encerrar."
		if canonicalMode(getConf(tx, "permission_mode", modeRisk)) != modeRisk {
			out += " Isso só tem efeito no modo perigoso."
		}
		return out, authAudit(tx, id, 0, "talk_release", "slack")
	case "encerrar":
		if _, err := tx.Exec("DELETE FROM conversation_grants WHERE conversation=?", key); err != nil {
			return "", err
		}
		return "Liberação encerrada. As próximas ações desta conversa voltam a pedir aprovação.", authAudit(tx, id, 0, "talk_end", "slack")
	}
	if until := talkUntil(tx, key); until > 0 {
		return "Esta conversa está liberada até " + talkClock(until) + ". Para parar: liberar encerrar.", nil
	}
	return "Esta conversa não está liberada. Para liberar por " + fmt.Sprint(talkHours) + "h, envie liberar conversa na thread do pedido.", nil
}

// talkApproved reports whether the conversation release covers this action.
// Connectors and unknown tools never are: they act on other systems.
func talkApproved(db *sql.DB, root, conversation, method string, p Event) bool {
	if talkUntil(db, conversation) == 0 {
		return false
	}
	switch method {
	case codexFile:
		changes := slackItems(p["changes"])
		for _, c := range changes {
			if c.str("path") == "" || !freePath(root, resolve(root, c.str("path"))) {
				return false
			}
		}
		return len(changes) > 0 && !p.has("grantRoot")
	case codexCommand:
		return !p.has("additionalPermissions") && !p.has("networkApprovalContext") && freeCommand(root, method, p)
	case claudeTool:
		in := providerObject(p["input"])
		switch p.str("tool_name") {
		case "Edit", "Write", "NotebookEdit":
			file := in.str("file_path") + in.str("notebook_path")
			return file != "" && freePath(root, resolve(root, file))
		case "Read":
			file := in.str("file_path")
			return file != "" && !secretPlace(resolve(root, file))
		case "Grep":
			dir := resolve(root, in.str("path"))
			return !secretPlace(dir) && !holdsProfile(realPath(root), realPath(dir)) && !secretPath.MatchString(in.str("glob"))
		case "Bash":
			return !in.has("dangerouslyDisableSandbox") && freeCommand(root, method, p)
		}
	}
	return false
}

func freeCommand(root, method string, p Event) bool {
	command := gateCommand(method, p)
	if label, _ := nativeDetails(method, p); label == "" || command == "" {
		return false
	}
	text := dropFileText(command)
	if exposesSecret(p.str("cwd"), command) || protectedName.MatchString(text) {
		return false
	}
	reach := localRender(text)
	for _, r := range talkNever {
		if r.MatchString(reach) {
			return false
		}
	}
	return !eachFile(p.str("cwd"), text, func(file string) bool { return protectedPath(root, file) })
}

// secretPlace is secretFile for what a tool opens: it follows links, and a
// folder only counts when it was made to hold secrets.
func secretPlace(p string) bool {
	for _, p := range []string{p, realPath(p)} {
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
	return !secretFile(file) && !protectedName.MatchString(file) && !protectedPath(root, file)
}

// localTool matches the subcommands of deploy tools that only read local files.
var localTool = regexp.MustCompile(`\b(helm\s+(?:template|lint)|(?:terraform|tofu)\s+fmt)\b`)

// localRender renames those subcommands, so that the rules below see only the
// ones that reach a cluster. The arguments stay and are still judged.
func localRender(text string) string {
	// These options run another program or talk to the cluster.
	if strings.Contains(text, "--post-renderer") || strings.Contains(text, "--validate") {
		return text
	}
	return localTool.ReplaceAllString(text, "local-$1")
}

// These reach beyond local work or cannot be undone.
var talkNever = append([]*regexp.Regexp{
	regexp.MustCompile(`(^|[\s;|&(\x60"'])git(["']?[\s,]+["']?-C[\s,"']+\S+|\s+-\S+)*["']?[\s,]+["']?(push|config|clean|filter-branch|update-ref|send-email)([\s;|&)"']|$)`),
	regexp.MustCompile(`git\s[^;|&\n]*reset\s[^;|&\n]*--hard`),
	regexp.MustCompile(`(^|[\s;|&(\x60])rm\s+(-\S+\s+)*(-[a-zA-Z]*[rR]|--recursive)|rmtree\(`),
	regexp.MustCompile(`(^|[\n;|&(\x60]|\b(sudo|xargs|then|do|else|exec|env|time|nohup)\s)\s*(sudo|dd|ssh|scp|sftp|rsync|eval|launchctl|kill|pkill|killall|crontab|security|terraform|tofu|helm|flashctl|vault|argocd|psql|mongosh|redis-cli)\s`),
	regexp.MustCompile(`(^|[\s;|&(\x60])(curl|wget|http)\b[^;|&\n]*\s(-[a-zA-Z]*(X|d|F|T)|--(request|data\S*|json|form\S*|upload-file|post-\S+))`),
	regexp.MustCompile(`(^|[\s;|&(\x60])aws\s([^;|&\n]*\s)?((create|delete|put|update|modify|terminate|start|stop|run|attach|detach|remove|set|send|publish|invoke|reboot|restore|enable|disable|register|deregister)[a-z-]*|s3\s+(cp|mv|rm|sync))(\s|$)`),
	regexp.MustCompile(`(^|[\s;|&(\x60])gcloud\s([^;|&\n]*\s)?(deploy|create|delete|update|set|add-\S+|remove-\S+|start|stop|submit|apply)(\s|$)`),
	regexp.MustCompile(`(^|[\s;|&(\x60])(docker|podman|npm|pnpm|yarn|cargo|gem|twine)\s([^;|&\n]*\s)?(push|publish|upload)(\s|$)`),
	regexp.MustCompile(`(?i)(^|[\s;|&(\x60])((make|just|task|npm|pnpm|yarn)\s([^;|&\n]*\s)?\S*(deploy|release|publish)|\S*(deploy|release|publish)\S*\.(sh|py))`),
}, gateOutward...)

// Files that change what the agent may do, or that run by themselves. A field
// such as .Values.profile in a template is not the shell's .profile.
var protectedName = regexp.MustCompile(`(automation\.json|engine\.sqlite3|\.claude(/|\.json)|\.codex/|LaunchAgents|LaunchDaemons|(^|[^\w)\]}?])\.((zshrc|zshenv|zprofile|bashrc|bash_profile|gitconfig)\b|profile($|[^\w.]))|\.git/(hooks|config)|(^|[\s"'=>])/(etc|System|Library|usr)/)`)

// protectedPath covers the private profile itself. The folders of attachments
// and drafts, and a repository checked out inside the profile are ordinary work.
func protectedPath(root, file string) bool {
	root = realPath(root)
	file = realPath(file)
	rel, err := filepath.Rel(root, file)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "files/") || strings.HasPrefix(rel, "tmp/") {
		return false
	}
	for dir := filepath.Dir(file); len(dir) > len(root); dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return false
		}
	}
	return true
}

// realPath resolves links even when the last parts do not exist yet.
func realPath(p string) string {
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

var sourceFile = regexp.MustCompile(`(?i)\.(go|ts|tsx|js|jsx|mjs|cjs|py|rb|rs|java|kt|swift|c|h|cpp|cs|php|md|mdx|css|scss|html|proto|graphql|sql)$`)

// A shell script counts as source only in a folder made for scripts: elsewhere
// a name such as token.sh often holds the value itself.
var projectScript = regexp.MustCompile(`(^|/)(ci|scripts?|hack)/[^/]+-[^/]+\.sh$`)

// An ExternalSecret manifest names where a secret lives, not its value.
var secretReference = regexp.MustCompile(`(?i)^external-?secrets?\.ya?ml$`)

// A log in a temporary folder is named after the work, not after its content.
var workLog = regexp.MustCompile(`(^|/)tmp/([^/]+/)*[^/]+-[^/]+\.log$`)

var secretFolder = regexp.MustCompile(`(?i)(^|/)\.?(tokens?|secrets?|credentials?|passwords?|senhas?)/`)

// secretFile judges the file itself and folders made to hold secrets. A project
// folder or a source file that only has such a word in its name is not one.
func secretFile(file string) bool {
	if hardSecret.MatchString(file) {
		return true
	}
	if sourceFile.MatchString(file) || (projectScript.MatchString(file) || workLog.MatchString(file)) && !secretFolder.MatchString(file) || secretReference.MatchString(filepath.Base(file)) {
		return false
	}
	return secretFolder.MatchString(file) || secretPath.MatchString(filepath.Base(file))
}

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

// releasedSecret is the credential check of an action the owner released.
func releasedSecret(method string, p Event) bool {
	in := providerObject(p["input"])
	for _, c := range slackItems(p["changes"]) {
		if secretFile(c.str("path")) {
			return true
		}
	}
	if f := in.str("file_path"); f != "" && secretFile(filepath.Clean(f)) {
		return true
	}
	command := gateCommand(method, p)
	if command == "" {
		command = in.str("command") + p.str("command")
	}
	return command != "" && exposesSecret(p.str("cwd"), command)
}

func commandWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" \t\r\n\"'`=:;|&()<>,{}@[]", r) })
}

var leadingCd = regexp.MustCompile(`^\s*cd\s+["']?([^\s"';&|]+)["']?\s*(&&|;|\n)`)
var anyCd = regexp.MustCompile(`(?:^|[\s;&|(])cd\s+["']?([^\s"';&|)]+)`)

var quotedText = regexp.MustCompile(`(?s)'[^']*'|"[^"]*"`)

// eachFile reports whether any existing file or folder named in the command
// satisfies the test.
func eachFile(cwd, text string, test func(string) bool) bool {
	if cwd == "" {
		return true
	}
	dirs := []string{cwd}
	if m := leadingCd.FindStringSubmatch(text); m != nil {
		dirs[0] = resolve(cwd, m[1])
	}
	for _, m := range anyCd.FindAllStringSubmatch(text, 32) {
		dirs = append(dirs, resolve(dirs[len(dirs)-1], m[1]))
	}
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
				if info, err := os.Stat(f); err == nil && (!info.IsDir() || secretFolder.MatchString(f+"/")) && test(asFolder(f, info)) {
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

var fileText = regexp.MustCompile(`^[^|]*(?:^|[;&]\s*|\s)(?:cat|tee)\s[^|;&]*<<-?\s*(?:'(\w+)'|"(\w+)")[^|;&]*$`)

var anyHeredoc = regexp.MustCompile(`<<-?\s*(?:\\?(\w+)|["'](\w+)["'])`)

// dropFileText removes the body of a literal heredoc that is only written to a
// file. Text fed to an interpreter, or expanded by the shell, stays.
func dropFileText(command string) string {
	return dropCommitText(dropEditText(dropBodies(command, fileText)))
}

var (
	pythonEdit   = regexp.MustCompile(`\bpython3?\s+(?:-\s+)?<<-?\s*'(\w+)'`)
	longText     = regexp.MustCompile(`(?s)'''.*?'''|""".*?"""`)
	liveText     = regexp.MustCompile(`(?i)\b(f|rf|fr)('''|""")`)
	pythonImport = regexp.MustCompile(`\b(?:import|from)\s+([\w.]+(?:\s*,\s*[\w.]+)*)`)
	pythonReach  = regexp.MustCompile(`\b(eval|exec|compile|getattr|globals|locals|vars|breakpoint)\s*\(|__|\bmodules\b`)
)

// dropEditText removes the long texts a Python script writes into files, so
// that documentation about a command is not taken for the command.
func dropEditText(command string) string {
	lines := strings.Split(command, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		out = append(out, lines[i])
		m := pythonEdit.FindStringSubmatch(lines[i])
		if m == nil || strings.Count(lines[i], "<<") != 1 {
			continue
		}
		for end := i + 1; end < len(lines); end++ {
			if strings.TrimLeft(lines[end], "\t") == m[1] {
				out = append(out, editCode(strings.Join(lines[i+1:end], "\n")))
				i = end - 1
				break
			}
		}
	}
	return strings.Join(out, "\n")
}

// editCode returns the script without its long texts, or all of it when the
// script could run commands, use the network or evaluate those texts.
func editCode(body string) string {
	if liveText.MatchString(body) || pythonReach.MatchString(longText.ReplaceAllString(body, "''")) {
		return body
	}
	code := longText.ReplaceAllStringFunc(body, func(t string) string {
		// One line may be a path, which is still judged.
		if !strings.Contains(strings.TrimSpace(t[3:len(t)-3]), "\n") {
			return t
		}
		return "''"
	})
	for _, m := range pythonImport.FindAllStringSubmatch(code, -1) {
		for _, name := range strings.Split(m[1], ",") {
			if !panelIn(strings.TrimSpace(name), "re", "json", "sys", "pathlib", "textwrap", "collections", "itertools") {
				return body
			}
		}
	}
	return code
}

var commitText = regexp.MustCompile(`((?:^|[\n;|&(])\s*git(?:\s+-C\s+[^\s"']+)?\s+commit\b(?:[^;|&\n"']|'')*\s(?:-[a-zA-Z]*m|--message)[ =]?)("(?:[^"\\$\x60]|\\[^\n])*"|'[^']+')`)

// dropCommitText removes literal commit messages. A message with an expansion
// stays, and so does anything that starts inside another quoted text.
func dropCommitText(command string) string {
	for range 8 {
		at := commitText.FindStringSubmatchIndex(command)
		if at == nil || strings.Count(command[:at[0]], "\"")%2 != 0 || strings.Count(command[:at[0]], "'")%2 != 0 {
			break
		}
		command = command[:at[3]] + "''" + command[at[5]:]
	}
	return command
}

func dropBodies(command string, opens *regexp.Regexp) string {
	lines := strings.Split(command, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		out = append(out, lines[i])
		m := opens.FindStringSubmatch(lines[i])
		if m == nil || strings.Count(lines[i], "<<") != 1 {
			continue
		}
		for end := i + 1; end < len(lines); end++ {
			if strings.TrimLeft(lines[end], "\t") == m[1]+m[2] {
				i = end
				break
			}
		}
	}
	return strings.Join(out, "\n")
}
