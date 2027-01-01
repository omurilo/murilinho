package app

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/store"
)

// A conversation release means what it says: from then on the conversation runs
// without asking, until the owner ends it. Only what is hard to take back or
// reaches production, credentials and messages still ask.
const (
	talkSource = "slack-talk"
	talkYears  = 100
	talkAsks   = "Merge, deploy, pipeline e mudança em cluster ou nuvem rodam quando você pedir na mensagem; sem pedido, perguntam. Sempre perguntam: valor de credencial, apagar em cluster ou nuvem, push forçado, mensagens e as regras do próprio bot."
)

var talkCmd = regexp.MustCompile(`^(?:liberar|libera[cç][aã]o)(?: (conversa|cluster|status|encerrar))?$`)

func talkUntil(q interface {
	QueryRow(string, ...any) *sql.Row
}, conversation string) float64 {
	var until float64
	if conversation == "" || q.QueryRow("SELECT until FROM conversation_grants WHERE conversation=? AND until>?", conversation, store.Now()).Scan(&until) != nil {
		return 0
	}
	return until
}

func releaseTalk(tx *sql.Tx, conversation string) error {
	_, err := tx.Exec("INSERT OR REPLACE INTO conversation_grants(conversation,created,until) VALUES(?,?,?)", conversation, store.Now(), store.Now()+talkYears*365*86400)
	return err
}

func talkCommand(tx *sql.Tx, id int64, e Event, v string) (string, error) {
	key := eventConversation(e)
	if v == "conversa" || v == "cluster" || v == "encerrar" {
		if !slackOwnerRequest(e) || !ownerHome(e.Str("channel")) || e.Has("files") || e.Has("attachments") || e.Has("subtype") || e.Has("edited") || e.Has("_review_resume") {
			return "Use uma mensagem nova na DM do bot ou no canal de trabalho, sem anexos.", nil
		}
		if e.Str("thread_ts") == "" {
			return "Envie dentro da thread do pedido. A liberação vale só para ela.", nil
		}
	}
	switch v {
	case "conversa":
		if err := releaseTalk(tx, key); err != nil {
			return "", err
		}
		out := "Conversa liberada daqui para frente. " + talkAsks + " Para parar: liberar encerrar."
		if canonicalMode(store.Conf(tx, "permission_mode", modeRisk)) != modeRisk {
			out += " Isso só tem efeito no modo perigoso."
		}
		return out, authAudit(tx, id, 0, "talk_release", "slack")
	case "cluster":
		if talkUntil(tx, key) == 0 {
			return "Libere a conversa antes: liberar conversa.", nil
		}
		if err := releaseCluster(tx, key); err != nil {
			return "", err
		}
		return "Mudança em cluster liberada nesta conversa, em qualquer ambiente. Apagar recursos continua perguntando. Para parar: liberar encerrar.", authAudit(tx, id, 0, "talk_cluster", "slack")
	case "encerrar":
		if _, err := tx.Exec("DELETE FROM config WHERE key=?", clusterKey(key)); err != nil {
			return "", err
		}
		if _, err := tx.Exec("DELETE FROM conversation_grants WHERE conversation=?", key); err != nil {
			return "", err
		}
		return "Liberação encerrada. As próximas ações desta conversa voltam a pedir aprovação.", authAudit(tx, id, 0, "talk_end", "slack")
	}
	if talkUntil(tx, key) > 0 {
		if clusterReleased(tx, key) {
			return "Esta conversa está liberada, inclusive para mudança em cluster. Para parar: liberar encerrar.", nil
		}
		return "Esta conversa está liberada. " + talkAsks + " Para parar: liberar encerrar.", nil
	}
	return "Esta conversa não está liberada. Para liberar, envie liberar conversa na thread do pedido.", nil
}

// talkApproved reports whether the conversation release covers this action.
// Unknown tools never are, and connectors only when their name is harmless.
func talkApproved(db *sql.DB, root, conversation, method string, p Event) bool {
	if talkUntil(db, conversation) == 0 {
		return false
	}
	held := talkHeld(root, method, p)
	return len(held) == 0 || onlyCluster(held) && clusterReleased(db, conversation)
}

// talkHeld lists why an action asks in a released conversation.
func talkHeld(root, method string, p Event) []string {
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
				return []string{heldBot}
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
			return free(file != "" && freePath(root, resolve(root, file)), heldBot)
		case "Read":
			file := in.Str("file_path")
			return free(file != "" && !secretPlace(resolve(root, file)), heldSecret)
		case "Grep":
			dir := resolve(root, in.Str("path"))
			return free(!secretPlace(dir) && !holdsProfile(realPath(root), realPath(dir)) && !secretPath.MatchString(in.Str("glob")), heldSecret)
		case "Bash":
			if in.Has("dangerouslyDisableSandbox") {
				return []string{heldTool}
			}
			return commandHeld(root, method, p)
		}
		if p.Str("tool_name") == "WebFetch" {
			return []string{heldSite}
		}
		return free(freeConnector(p.Str("tool_name")), heldTool)
	}
	return []string{heldTool}
}

func commandHeld(root, method string, p Event) (held []string) {
	command, cwd := gateCommand(method, p), p.Str("cwd")
	if label, _ := nativeDetails(method, p); label == "" || command == "" {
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
		add(heldSecret)
	}
	if touchesOwn(root, cwd, text) {
		add(heldBot)
	}
	reach := workReach(root, cwd, localRender(strings.ReplaceAll(text, "\\\n", " ")))
	for _, r := range talkNever {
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
	return memoryNote.FindString(file) == file && file != "" || !secretFile(file) && !protectedName.MatchString(file) && !protectedPath(root, file)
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
var talkNever = []heldRule{
	{regexp.MustCompile(`(^|[\s;|&(\x60"'])git(["']?[\s,]+["']?-C[\s,"']+\S+|\s+-\S+)*["']?[\s,]+["']?(push|config|clean|filter-branch|update-ref|send-email)([\s;|&)"']|$)`), heldGit},
	{regexp.MustCompile(`git\s[^;|&\n]*reset\s[^;|&\n]*--hard`), heldDelete},
	{regexp.MustCompile(`(^|[\s;|&(\x60])rm\s+(-\S+\s+)*(-[a-zA-Z]*[rR]|--recursive)|rmtree\(`), heldDelete},
	{regexp.MustCompile(`(^|[\n;|&(\x60]|\b(sudo|xargs|then|do|else|exec|env|time|nohup)\s)\s*(sudo|dd|ssh|scp|sftp|rsync|eval|launchctl|crontab|security|terraform|tofu|flashctl|vault|argocd|psql|mongosh|redis-cli)\s`), heldDeploy},
	{regexp.MustCompile(`(^|[\s;|&(\x60])(curl|wget|http)\b[^;|&\n]*\s(-[a-zA-Z]*(X|d|F|T)|--(request|data\S*|json|form\S*|upload-file|post-\S+))`), heldSend},
	{regexp.MustCompile(`(^|[\s;|&(\x60])aws\s([^;|&\n]*\s)?((create|delete|put|update|modify|terminate|start|stop|run|attach|detach|remove|set|send|publish|invoke|reboot|restore|enable|disable|register|deregister)[a-z-]*|s3\s+(cp|mv|rm|sync))(\s|$)`), heldCloud},
	{regexp.MustCompile(`(^|[\s;|&(\x60])gcloud\s([^;|&\n]*\s)?(deploy|create|delete|update|set|add-\S+|remove-\S+|start|stop|submit|apply)(\s|$)`), heldCloud},
	{regexp.MustCompile(`(^|[\s;|&(\x60])(docker|podman|npm|pnpm|yarn|cargo|gem|twine)\s([^;|&\n]*\s)?(push|publish|upload)(\s|$)`), heldCloud},
	{regexp.MustCompile(`(?i)(^|[\s;|&(\x60])((make|just|task|npm|pnpm|yarn)\s([^;|&\n]*\s)?\S*(deploy|release|publish)|\S*(deploy|release|publish)[^\s/]*\.(sh|py))`), heldDeploy},
	{regexp.MustCompile(`\b(kill|pkill|killall)\b[^;|&\n]*murilinho`), heldBot},
	{gateRemote, heldRemote},
	{gateAPI, heldRemote},
	{gateMessage, heldSend},
	{gateRecord, heldRecord},
}

// Files that change what the agent may do, or that run by themselves. A field
// such as .Values.profile in a template is not the shell's .profile.
var protectedName = regexp.MustCompile(`(automation\.json|engine\.sqlite3|\.claude(/|\.json)|\.codex/|LaunchAgents|LaunchDaemons|\.config/(systemd|autostart|environment\.d)/|(^|[^\w)\]}?])\.((zshrc|zshenv|zprofile|bashrc|bash_profile|gitconfig)\b|profile($|[^\w.]))|\.git/(hooks|config)|(^|[\s"'=>])/(etc|System|Library|usr)/)`)

// protectedPath covers the private profile itself. The folders of attachments
// and drafts, and a repository checked out inside the profile are ordinary work.
func protectedPath(root, file string) bool {
	root = realPath(root)
	file = realPath(file)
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
	if secretFolder.MatchString(file) {
		return true
	}
	return secretPath.MatchString(filepath.Base(file)) && !trackedTemplate(file)
}

var templateFile = regexp.MustCompile(`(?i)\.(ya?ml|tpl|tmpl|tf)$`)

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
	in := base.Map(p["input"])
	for _, c := range base.Items(p["changes"]) {
		if secretFile(c.Str("path")) {
			return true
		}
	}
	if f := in.Str("file_path"); f != "" && secretFile(filepath.Clean(f)) {
		return true
	}
	command := gateCommand(method, p)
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

var fileText = regexp.MustCompile(`^[^|]*(?:^|[;&]\s*|\s)(?:cat|tee)\s[^|;&]*<<-?\s*(?:'(\w+)'|"(\w+)")[^|;&]*$`)

// searchText is the literal pattern of a search: what it looks for is not what
// it opens. Options that take a file or a value before the pattern stay.
var searchText = regexp.MustCompile(`(\b(?:grep|egrep|rg)(?:[ \t]+-[a-eg-zB-Z]+)*[ \t]+)('[^']*'|"[^"$\x60\\]*")`)

func dropSearchText(command string) string {
	for from := 0; from < len(command); {
		at := searchText.FindStringSubmatchIndex(command[from:])
		if at == nil {
			break
		}
		start, end := from+at[4], from+at[5]
		if strings.Count(command[:start], "\"")%2 == 0 && strings.Count(command[:start], "'")%2 == 0 {
			command = command[:start] + "''" + command[end:]
			end = start + 2
		}
		from = end
	}
	return command
}

// noteText opens a literal text given as a commit message or PR description.
var noteText = regexp.MustCompile(`\s(?:-m|-b|-d|--message|--body|--description)[ =]?"\$\(cat\s+<<-?\s*(?:'(\w+)'|"(\w+)")\s*$`)

// bodyText opens a PR description given on the standard input.
var bodyText = regexp.MustCompile(`^(?:[^|]*[;&]\s*|\s*)(?:gh|glab)\s+(?:pr|mr|issue)\s+(?:create|edit|update|comment|note)\b[^|;&]*\s(?:--body-file|-F)[ =]-\s*<<-?\s*(?:'(\w+)'|"(\w+)")[^;&]*$`)

var anyHeredoc = regexp.MustCompile(`<<-?\s*(?:\\?(\w+)|["'](\w+)["'])`)

// dropFileText removes the body of a literal heredoc that is only written to a
// file. Text fed to an interpreter, or expanded by the shell, stays.
func dropFileText(command string) string {
	return dropSearchText(dropCommitText(dropEditText(dropBodies(dropBodies(dropBodies(command, fileText), noteText), bodyText))))
}

var (
	pythonEdit   = regexp.MustCompile(`\bpython3?\s+(?:-[IBuE]+\s+)*(?:-\s+)?<<-?\s*'(\w+)'`)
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
			if !base.In(strings.TrimSpace(name), "re", "json", "sys", "io", "pathlib", "textwrap", "collections", "itertools") {
				return body
			}
		}
	}
	return lineText.ReplaceAllStringFunc(code, func(t string) string {
		if strings.Contains(strings.TrimSpace(t[1:len(t)-1]), " ") {
			return "''"
		}
		return t
	})
}

// lineText is a one-line string. With spaces it is prose, not a file name.
var lineText = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'`)

var commitText = regexp.MustCompile(`((?:^|[\n;|&(])\s*(?:git(?:\s+-(?:C\s+|c\s+[\w.]+=)[^\s"']+)*\s+commit\b(?:[^;|&\n"']|'')*\s(?:-[a-zA-Z]*m|--message)|(?:gh|glab)\s+(?:pr|mr|issue)\s+(?:create|edit|update|comment|note)\b(?:\\\n|[^;|&\n"']|'')*\s(?:-[tbdm]|--(?:title|body|description|message)))[ =]?)("(?:[^"\\$\x60]|\\[^\n])*"|'[^']+')`)

// dropCommitText removes literal commit messages. A message with an expansion
// stays, and so does anything that starts inside another quoted text.
func dropCommitText(command string) string {
	for range 12 {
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
