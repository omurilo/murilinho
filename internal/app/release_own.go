package app

import (
	"database/sql"
	"path/filepath"
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

// Why a released conversation still asks. The owner sees the reason, and one of
// them, changes in a cluster, can also be released for the conversation.
const (
	heldCluster = "mudança em cluster"
	heldErase   = "apagar em cluster"
	heldGit     = "push na main, push forçado ou configuração do git"
	heldDelete  = "apagar pastas ou descartar mudanças"
	heldDeploy  = "deploy, processo ou comando de sistema"
	heldSend    = "envio de dados para fora"
	heldCloud   = "mudança em nuvem ou publicação de pacote"
	heldRemote  = "merge, aprovação, pipeline ou mudança pela API"
	heldSecret  = "possível acesso a credenciais"
	heldRecord  = "gravação de áudio"
	heldBot     = "arquivos do próprio bot ou configuração do computador"
	heldTool    = "ferramenta fora do trabalho local"
)

type heldRule struct {
	*regexp.Regexp
	why string
}

func clusterKey(conversation string) string { return "talk_cluster:" + conversation }

func clusterReleased(q interface {
	QueryRow(string, ...any) *sql.Row
}, conversation string) bool {
	var at float64
	return talkUntil(q, conversation) > 0 && q.QueryRow("SELECT value FROM config WHERE key=?", clusterKey(conversation)).Scan(&at) == nil
}

func releaseCluster(tx *sql.Tx, conversation string) error {
	_, err := tx.Exec("INSERT OR REPLACE INTO config(key,value) VALUES(?,?)", clusterKey(conversation), store.Now())
	return err
}

var (
	kubeCall  = regexp.MustCompile(`(?:^|[\s;|&(\x60"'])(?:kubectl|oc)((?:[ \t]+[^\s;|&]+)+)`)
	kubeDry   = regexp.MustCompile(`\s--dry-run=(server|client)\b`)
	helmCall  = regexp.MustCompile(`(?:^|[\n;|&(\x60]|\b(?:sudo|xargs|then|do|else|exec|env|time|nohup)\s)\s*helm((?:[ \t]+[^\s;|&]+)+)`)
	localKube = regexp.MustCompile(`^(kind-|k3d-|colima|minikube|docker-desktop|rancher-desktop)[\w.-]*$`)
	kubeWrite = regexp.MustCompile(`^(apply|create|delete|edit|patch|replace|scale|set|rollout|exec|cp|drain|cordon|uncordon|taint|label|annotate|run|expose|autoscale|proxy|attach|debug|certificate)$`)
	helmRead  = regexp.MustCompile(`^(list|ls|status|history|show|search|dependency|dep|version|pull|template|lint|help|verify)$`)
	allFlags  = regexp.MustCompile(`--(post-renderer|validate)\b`)
)

// callVerb finds the subcommand after the options, and whether the target is a
// cluster on this Mac. An option it does not know makes the answer uncertain.
func callVerb(args string) (verb, next string, local, sure bool) {
	sure = true
	words := strings.Fields(args)
	for i := 0; i < len(words); i++ {
		w := strings.Trim(words[i], `"'()`)
		name, value, joined := strings.Cut(w, "=")
		switch {
		case base.In(name, "-n", "--namespace", "--context", "--kube-context", "--kubeconfig", "--cluster", "--user", "--request-timeout", "-l", "--selector", "-o", "--output", "-f", "--filename", "-c", "--container"):
			if !joined && i+1 < len(words) {
				i++
				value = strings.Trim(words[i], `"'()`)
			}
			if base.In(name, "--context", "--kube-context") {
				local = localKube.MatchString(value)
			}
		case strings.HasPrefix(w, "-"):
			if verb == "" && !joined {
				sure = false
			}
		case w == "":
		case verb == "":
			verb = w
		case next == "":
			next = w
		}
	}
	return
}

// clusterReach reports what the kubectl and helm calls change, if anything.
func clusterReach(text string) (out []string) {
	for _, m := range kubeCall.FindAllStringSubmatch(text, -1) {
		verb, next, local, sure := callVerb(m[1])
		if !sure || strings.ContainsAny(verb, "$`") {
			// Judge by every word when the subcommand is not certain.
			local, verb = false, "apply"
			found := strings.Contains(m[1], "$")
			for _, w := range strings.Fields(m[1]) {
				if w = strings.Trim(w, `"'()`); kubeWrite.MatchString(w) {
					found = true
					if base.In(w, "delete", "drain") {
						verb = "delete"
					}
				}
			}
			if !found {
				continue
			}
		}
		if local || kubeDry.MatchString(m[1]) || !kubeWrite.MatchString(verb) || verb == "rollout" && base.In(next, "status", "history") {
			continue
		}
		out = append(out, map[bool]string{true: heldErase, false: heldCluster}[base.In(verb, "delete", "drain")])
	}
	for _, m := range helmCall.FindAllStringSubmatch(text, -1) {
		verb, _, local, sure := callVerb(m[1])
		renders := allFlags.MatchString(text)
		if local && !renders || sure && helmRead.MatchString(verb) && !renders {
			continue
		}
		out = append(out, map[bool]string{true: heldErase, false: heldCluster}[base.In(verb, "uninstall", "delete", "del", "un")])
	}
	return
}

const callEnd = `([ \t]*(?:2>&1|2>[ \t]*/dev/null)?[ \t]*)($|[;|&\n)>])`

var (
	ownStart = `((?:^|[\n;|&(])[ \t]*)`
	ownDB    = regexp.MustCompile(ownStart + `sqlite3((?:[ \t]+-(?:readonly|header|noheader|json|column|csv|line|list|box|table|markdown))+)[ \t]+["']?([\w./~-]*engine\.sqlite3)["']?((?:[ \t]+(?:"(?:[^"\\$\x60]|\\[$"]|\$\.)*"|'[^']*'|\.tables|\.schema))+)` + callEnd)
	ownQuery = regexp.MustCompile(`(?i)^\s*(select|with|explain|pragma\s+\w+(\(\w+\))?\s*;?\s*$|\.tables|\.schema)\b?`)
	ownWrite = regexp.MustCompile(`(?i)\n\s*\.|\b(attach|vacuum|load_extension|writefile|readfile|fts3_tokenizer|edit)\b`)
	ownArg   = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'[^']*'|\.\w+`)
	ownCall  = regexp.MustCompile(ownStart + `([\w./~-]*/murilinho)[ \t]+(?:dm-context[ \t]+(?:--help|[0-9]+[ \t]+[0-9]+)|status|audit|version|--help|help|monitor|automation|(?:remoto|remote|permissao|permission|motor|engine|gate|approval-ttl|update)[ \t]+status)` + callEnd)
	readCall = regexp.MustCompile(ownStart + `(?:ls|cat|head|tail|wc|stat|file|du|shasum|md5|cmp|diff|strings|grep|egrep)((?:[ \t]+(?:"[^"$\x60]*"|'[^']*'|"?\$\w+[\w./-]*"?|2>&1|2>[ \t]*/dev/null|[^\s;|&()<>"'\x60$]+))+)`)
)

// dropOwnReads removes the calls that only consult the bot itself: its database
// opened read-only and its own status commands. What follows them stays.
func dropOwnReads(root, cwd, text string) string {
	dir := cwd
	if m := leadingCd.FindStringSubmatch(text); m != nil {
		dir = resolve(cwd, m[1])
	}
	if len(anyCd.FindAllString(text, 3)) > 1 {
		return text
	}
	own := func(p, name string) bool { return realPath(resolve(dir, p)) == filepath.Join(realPath(root), name) }
	// Each match takes the separator the next one needs, so go over it again.
	for range 8 {
		before := text
		text = ownDB.ReplaceAllStringFunc(text, func(s string) string {
			m := ownDB.FindStringSubmatch(s)
			if !strings.Contains(m[2], "-readonly") || !own(m[3], "engine.sqlite3") || ownWrite.MatchString(m[4]) {
				return s
			}
			for _, a := range ownArg.FindAllString(m[4], -1) {
				if !ownQuery.MatchString(strings.Trim(a, `"'`)) {
					return s
				}
			}
			return m[1] + "own-read" + m[5] + m[6]
		})
		text = ownCall.ReplaceAllStringFunc(text, func(s string) string {
			m := ownCall.FindStringSubmatch(s)
			if !own(m[2], "murilinho") {
				return s
			}
			return m[1] + "own-read" + m[3] + m[4]
		})
		if text == before {
			break
		}
	}
	return text
}

// Files of the profile that hold no credential. Only reading them is free.
var ownPublic = regexp.MustCompile(`^(murilinho(\.previous)?|go-engine\.log|events\.(log|err)|automation\.json|start\.sh|[A-Z_]+\.md)$`)

// Settings that may hold tokens, even when only read.
var closedName = regexp.MustCompile(`\.claude\.json|\.claude/(settings|\.cred)|\.codex/(auth|config)|\.git/config|\.gitconfig`)

// touchesOwn reports whether the command may change the bot's rules, or opens
// a private file of the profile.
func touchesOwn(root, cwd, text string) bool {
	if closedName.MatchString(text) {
		return true
	}
	private := func(f string) bool {
		return protectedPath(root, f) && !ownPublic.MatchString(strings.TrimPrefix(realPath(f), realPath(root)+"/"))
	}
	if eachFile(cwd, text, private) {
		return true
	}
	rest := dropSkills(text)
	// A reader inside another command, or one that writes, stays.
	for range 8 {
		before := rest
		rest = readCall.ReplaceAllString(rest, "${1}only-read")
		if rest == before {
			break
		}
	}
	return protectedName.MatchString(rest) || eachFile(cwd, rest, func(f string) bool { return protectedPath(root, f) })
}

var (
	skillPath = regexp.MustCompile(`[^\s"'=:;|&()<>]*\.claude/plugins/[^\s"';|&()<>]*`)
	skillVar  = regexp.MustCompile(`(?:^|[\s;&(])(\w+)=["']?[^\s"'=;|&()<>]*\.claude/plugins/`)
	fileWrite = `(?:>>?[ \t]*|\b(?:tee|cp|mv|rm|ln|touch|chmod|mkdir|rsync|install|unzip|tar|patch|git|sed[ \t]+-i\S*|perl[ \t]+-\S*i\S*)\b[^;|&\n]*)["']?`
)

// dropSkills removes the paths of installed skills from a command that only
// reads or runs them. Changing a skill is changing what the agent does.
func dropSkills(text string) string {
	bodies := len(skillPath.FindAllString(text, -1)) != len(skillPath.FindAllString(dropBodies(text, anyHeredoc), -1))
	if bodies || strings.Contains(text, ".claude/plugins/..") || regexp.MustCompile(fileWrite+`[^\s"']*\.claude/plugins`).MatchString(text) {
		return text
	}
	for _, m := range skillVar.FindAllStringSubmatch(text, -1) {
		if regexp.MustCompile(fileWrite + `\$\{?` + m[1] + `\b`).MatchString(text) {
			return text
		}
	}
	if m := anyCd.FindAllStringSubmatch(text, -1); len(m) > 0 && fileChange.MatchString(text) {
		return text
	}
	return skillPath.ReplaceAllString(text, "skill")
}

var fileChange = regexp.MustCompile(fileWrite + `[\w.]`)

// heldNote explains an approval in a conversation already released.
func heldNote(held []string) string {
	if len(held) == 0 {
		return "A conversa está liberada, mas a avaliação deste comando ficou em dúvida."
	}
	return "A conversa está liberada, mas isto pergunta quando você não pediu na mensagem ou não dá para voltar atrás: " + strings.Join(held, "; ") + "."
}

// onlyCluster reports whether releasing cluster changes would be enough.
func onlyCluster(held []string) bool {
	for _, h := range held {
		if h != heldCluster {
			return false
		}
	}
	return len(held) > 0
}

const clusterConfirm = "Daqui para frente, esta conversa também altera clusters sem perguntar: apply, patch, scale, exec e helm upgrade, em qualquer ambiente, inclusive produção. Apagar recursos continua perguntando."

// heldButtons removes from a released conversation the button that would not
// change anything, or offers the wider release that would.
func heldButtons(blocks []Event, held string) {
	for _, b := range blocks {
		var keep []Event
		for _, x := range base.Items(b["elements"]) {
			if x.Str("action_id") == "approval_talk" {
				if held != "cluster" {
					continue
				}
				plain := func(s string) Event { return Event{"type": "plain_text", "text": s, "emoji": false} }
				x["text"] = plain("Liberar cluster na conversa")
				x["confirm"] = Event{"title": plain("Liberar mudança em cluster"), "text": plain(clusterConfirm), "confirm": plain("Liberar cluster"), "deny": plain("Voltar")}
			}
			keep = append(keep, x)
		}
		if keep != nil {
			b["elements"] = keep
		}
	}
}
