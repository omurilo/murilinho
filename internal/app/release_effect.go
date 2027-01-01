package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"murilinho/internal/base"
)

// A list of command names cannot see what a script does. In a released
// conversation two readings must agree before an action runs unasked: the
// rules of talkHeld and the evaluator, which also receives the scripts the
// command runs. A script nobody could read asks.
const (
	heldEffect = "efeito fora do computador ou difícil de desfazer, segundo o avaliador"
	heldScript = "roda um script que não consegui ler antes"
	heldCode   = "script que chama outro programa ou a rede para alterar algo"

	scriptLimit = 40000
	scriptMark  = "\n\n### FILE RUN BY THE COMMAND: "
)

type script struct {
	path, text string
	reviewed   bool
	inline     bool // its text is in the command itself
}

const callStart = `(?:^|[\n;|&(\x60]|\b(?:then|do|else|exec|time|nohup|xargs|env|sudo)[ \t]|\btimeout[ \t]+\S+[ \t]|(?:^|[\s;&(])\w+=[^\s;|&()]*[ \t])[ \t]*`

var (
	interpreterCall = regexp.MustCompile(callStart + `(?:\S*/)?(?:python[0-9.]*|node|bun|deno[ \t]+run|ruby|perl|bash|sh|zsh|source|\.|tsx|ts-node|osascript)((?:[ \t]+-[^\s;|&()<>]*)*)[ \t]+("[^"\n]*"|'[^'\n]*'|[^\s;|&()<>-][^\s;|&()<>]*)`)
	directCall      = regexp.MustCompile(callStart + `("?(?:\.{1,2}/|/|~/|\$\{?\w+\}?/)[^\s;|&()<>"]*"?)`)
	inlineFlag      = regexp.MustCompile(`(?:^|\s)(?:-[a-zA-Z]*[cemp]|--eval|--print|--version|--help)(?:\s|$)`)
	literalVar      = regexp.MustCompile(`\$\{?(\w+)\}?`)
	scriptName      = regexp.MustCompile(`\.(sh|bash|zsh|py|js|mjs|cjs|ts|rb|pl)$`)
	systemPath      = regexp.MustCompile(`^/(usr|bin|sbin|opt|System|Applications)/`)
)

// expandWord replaces the variables the command sets once to a plain text.
func expandWord(word, whole string) string {
	word = strings.Trim(word, `"'`)
	for range 4 {
		next := literalVar.ReplaceAllStringFunc(word, func(v string) string {
			name := literalVar.FindStringSubmatch(v)[1]
			sets := regexp.MustCompile(`(?:^|[\s;&(])`+name+`=("[^"\x60]*"|'[^']*'|[^\s;|&()"'\x60]*)`).FindAllStringSubmatch(whole, 3)
			if len(sets) == 0 && name == "HOME" {
				return "~"
			}
			if len(sets) != 1 || strings.Contains(sets[0][1], "$(") {
				return v
			}
			return strings.Trim(sets[0][1], `"'`)
		})
		if next == word {
			break
		}
		word = next
	}
	return word
}

// runScripts reads the script files a command runs. complete is false when one
// of them is unknown, so that nothing runs unread.
func runScripts(cwd, command string, depth int) (out []script, complete bool) {
	complete = true
	shell := dropBodies(command, anyHeredoc)
	dirs := []string{cwd}
	for _, m := range anyCd.FindAllStringSubmatch(shell, 16) {
		if d := expandWord(m[1], shell); !strings.Contains(d, "$") {
			dirs = append(dirs, resolve(dirs[len(dirs)-1], d))
		}
	}
	add := func(word string, sure bool) {
		name := expandWord(word, shell)
		if name == "" || name == "-" || strings.HasPrefix(name, "/dev/") || systemPath.MatchString(name) {
			return
		}
		// A file the same command writes is already in its text.
		quoted := regexp.QuoteMeta(filepath.Base(name))
		written := regexp.MustCompile(`(?:>[ \t]*|\btee[ \t]+)["']?[^\s"'<>|;&]*` + quoted + `["']?[^\n]*<<`).MatchString(command)
		if written && (sure || scriptName.MatchString(name)) {
			out = append(out, script{path: name, text: heredocs(command), inline: true})
		}
		if strings.ContainsAny(name, "$*?`") {
			if sure && !written {
				complete = false
			}
			return
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			file := realPath(resolve(dirs[i], name))
			info, err := os.Stat(file)
			if err != nil || info.IsDir() {
				continue
			}
			for _, s := range out {
				if s.path == file {
					return
				}
			}
			reviewed := installedSkill(file) || cleanTracked(file)
			if secretFile(file) {
				complete = false
				return
			}
			raw := []byte{}
			if info.Size() <= scriptLimit {
				raw, err = os.ReadFile(file)
			}
			isScript := scriptName.MatchString(file) || strings.HasPrefix(string(raw), "#!")
			switch {
			case err != nil:
				complete = false
			case len(raw) == 0 && info.Size() > 0:
				// Too long to read. A program is judged by its name, and so is
				// a script already under version control.
				if (sure || isScript) && !reviewed {
					complete = false
				}
			case !utf8.Valid(raw):
				if sure {
					complete = false
				}
			case sure || isScript:
				out = append(out, script{path: file, text: string(raw), reviewed: reviewed})
				if depth > 0 {
					more, _ := runScripts(filepath.Dir(file), string(raw), depth-1)
					out = append(out, more...)
				}
			}
			return
		}
		if sure && !written {
			complete = false
		}
	}
	for _, m := range interpreterCall.FindAllStringSubmatch(shell, 16) {
		if !inlineFlag.MatchString(m[1]) {
			add(m[2], true)
		}
	}
	for _, m := range directCall.FindAllStringSubmatch(shell, 16) {
		add(m[1], false)
	}
	return
}

// heredocs returns the texts a command writes or feeds to a program.
func heredocs(command string) string {
	kept := strings.Split(dropBodies(command, anyHeredoc), "\n")
	var out []string
	for _, line := range strings.Split(command, "\n") {
		if len(kept) > 0 && line == kept[0] {
			kept = kept[1:]
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func installedSkill(file string) bool { return strings.Contains(file, "/.claude/plugins/") }

// cleanTracked reports a file under version control without local changes.
func cleanTracked(file string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	git := func(args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "git", append([]string{"-C", filepath.Dir(file)}, args...)...)
	}
	if git("ls-files", "--error-unmatch", "--", filepath.Base(file)).Run() != nil {
		return false
	}
	return git("diff", "--quiet", "HEAD", "--", filepath.Base(file)).Run() == nil
}

// withScripts is what the evaluator reads.
func withScripts(cwd, command string) (text string, attached bool) {
	files, _ := runScripts(cwd, command, 2)
	for _, f := range files {
		if f.inline {
			continue
		}
		if utf8.RuneCountInString(command)+len(f.text) > 2*scriptLimit {
			break
		}
		command += scriptMark + f.path + "\n" + f.text
	}
	return command, len(files) > 0
}

var (
	codeCalls = regexp.MustCompile(`\b(subprocess|os\.system|os\.popen|popen|pty\.spawn|child_process|execSync|execFile|spawnSync|urllib|urlopen|requests\.|httpx|aiohttp|http\.client|boto3|socket\.|smtplib|fetch\(|axios|XMLHttpRequest|Net::HTTP)`)
	codeReads = regexp.MustCompile(`["'](start|stop|get)-query(-results)?["']`)
	codeAlter = regexp.MustCompile(`["'](POST|PUT|PATCH|DELETE|push|merge|publish|apply|deploy|destroy|upgrade|uninstall|delete|patch|scale|(?:create|update|delete|put|attach|detach|terminate|modify|set|add|remove|start|stop|run|invoke|send|publish|enable|disable)-[a-z-]+)["']|\.(post|put|patch|delete|(?:create|update|delete|put|send|terminate|modify|attach|detach|start|stop|invoke|publish)_\w+|invoke|publish|sendmail|send_message)\(|\bdata=|\b(git push|gh pr merge|kubectl (apply|delete|patch|scale)|terraform apply|helm upgrade)\b`)
)

// codeAlters reports code that both reaches another program or the network and
// names a change.
func codeAlters(text string) bool {
	return codeCalls.MatchString(text) && codeAlter.MatchString(codeReads.ReplaceAllString(text, "''"))
}

// scriptHeld judges what the command runs besides itself.
func scriptHeld(cwd, command string) (held []string) {
	files, complete := runScripts(cwd, command, 2)
	if !complete {
		held = append(held, heldScript)
	}
	if codeAlters(command) {
		return append(held, heldCode)
	}
	for _, f := range files {
		// Reviewed code is left to the evaluator, which sees the arguments too.
		if !f.reviewed && (codeAlters(f.text) || scriptName.FindString(f.path) != ".py" && scriptChanges(f.text)) {
			return append(held, heldCode)
		}
	}
	return
}

// scriptChanges applies the rules of a command to a script file.
func scriptChanges(text string) bool {
	text = workReach("/", "/", localRender(dropReads(dropFileText(text))))
	for _, r := range talkNever {
		if r.MatchString(text) {
			return true
		}
	}
	return len(clusterReach(text)) > 0
}

// dropReads renames calls whose name looks like a change but only consult.
func dropReads(text string) string {
	text = gitRead.ReplaceAllString(text, "${1}git-read$2")
	text = spokenText.ReplaceAllString(text, "$1$2 ''$3")
	text = logQuery.ReplaceAllString(text, "${1}aws-read")
	return flashRead.ReplaceAllString(text, "${1}flashctl-read")
}

var (
	gitRead    = regexp.MustCompile(`(^|[\s;|&(\x60])git(?:[ \t]+-C[ \t]+[^\s;|&()]+)?[ \t]+config(?:[ \t]+--(?:get|local|global|list))*(?:[ \t]+[a-zA-Z][\w.-]*)?[ \t]*($|[;|&\n)])`)
	spokenText = regexp.MustCompile(`((?:^|[\n;&])[ \t]*)(echo|printf(?:[ \t]+'%s\\n')?)[ \t]+'[^']*'([ \t]*(?:$|[;\n>]|&&))`)
	logQuery   = regexp.MustCompile(`(^|[\s;|&(\x60])aws(?:[ \t]+--(?:profile|region)[ =]\S+)*[ \t]+(?:logs[ \t]+(?:start-query|stop-query)|athena[ \t]+get-\S+)\b`)
	flashRead  = regexp.MustCompile(`(^|[\s;|&(\x60])flashctl(?:[ \t]+find\b|(?:[ \t]+[\w-]+)*[ \t]+(?:-h|--help)([\s;|&)]|$))`)
)

// memoryNote is the agent's own notebook. A note authorizes nothing: what asks
// is decided by the controller, not by what the agent remembers.
var memoryNote = regexp.MustCompile(`[^\s"'=:;|&()<>]*\.claude/projects/[\w.-]+/memory(?:/[\w-]+(?:\.md)?)?/?(["'\s;|&)]|$)`)

// codeToken is a program asked for a credential from inside a script.
var codeToken = regexp.MustCompile(`["'](?:get|print|auth|login|read)["'],\s*["'][\w-]*(?:token|secret|password|credential|key)s?["']`)

// bareToken tells the file named token from the word.
var bareToken = regexp.MustCompile(`(?:\b(?:cat|head|tail|less|more|cp|mv|ln|base64|xxd|od|hexdump|strings|openssl|tee|tar|zip|rsync|scp|open|sed|awk|cut|tr|jq|sort|shasum|md5|wc|diff|source|python3?|node|ruby|perl|curl|bash|sh)\b[^;|&\n]*|<[ \t]*|(?i:open|read\w*|file|path)\([^)\n]*|\bgrep\b[^;|&\n]*[ \t][^-\s][^\s]*)(?:^|[\s"'=</(])token(?:["'\s;|&)]|$)`)
var tokenWord = regexp.MustCompile(`(^|[\s"'=:,({\[|])token\b([^/.\w]|$)`)

// dropTokenWord removes the word where nothing opens a file with that name.
func dropTokenWord(text string) string {
	if bareToken.MatchString(text) {
		return text
	}
	return tokenWord.ReplaceAllString(text, "${1}word$2")
}

// forwarding reports an open tunnel to a cluster, where a call to this Mac
// reaches a service that is not on it.
var forwarding = func() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "pgrep", "-f", "kubectl.*port-forward").Run() == nil
}

var stopsProgram = regexp.MustCompile(`(^|[\s;|&(\x60])(kill|pkill|killall)\s`)

// needsReading is what the rules leave to the evaluator. With it off, these ask.
func needsReading(cwd, command string) bool {
	files, _ := runScripts(cwd, command, 0)
	return len(files) > 0 || stopsProgram.MatchString(workReach("/", cwd, command))
}

// held adds what the evaluator saw to the reasons shown to the owner.
func (g *commandGate) held(method string, p Event, held []string) []string {
	why := map[string]string{gateSerious: heldEffect, gateCluster: heldCluster}[g.last(method, p)]
	if why != "" && (why == heldCluster && !base.In(why, held...) || len(held) == 0) {
		held = append(held, why)
	}
	return held
}
