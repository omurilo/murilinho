package rules

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"murilinho/internal/base"
)

// workReach rewrites the parts of a command that act outside the machine or
// delete, but are ordinary work in a released conversation, so that heldRules
// sees only the rest. What is not recognized stays and asks.
func workReach(root, cwd, text string) string {
	text = currentBranch.ReplaceAllString(text, "HEAD")
	dir := ""
	if m := leadingCd.FindStringSubmatch(text); m != nil {
		dir = resolve(cwd, m[1])
	}
	text = plainPush.ReplaceAllStringFunc(text, func(s string) string {
		m := plainPush.FindStringSubmatch(s)
		if workPush(cwd, dir, m[2], m[3], text) {
			return m[1] + "work-push "
		}
		return s
	})
	text = plainRequest.ReplaceAllStringFunc(text, func(s string) string {
		// A literal text is only text. Any other expansion is another command.
		open := literalOpen.ReplaceAllString(s, "")
		if mergeFlag.MatchString(s) || strings.Contains(open, "$(") || strings.Contains(open, "`") {
			return s
		}
		return plainRequest.ReplaceAllString(s, "${1}work-request ")
	})
	text = plainRemove.ReplaceAllStringFunc(text, func(s string) string {
		m := plainRemove.FindStringSubmatch(s)
		if scratchOnly(root, dir, m[2], text) {
			return m[1] + "work-remove "
		}
		return s
	})
	tunnel := strings.Contains(text, "port-forward")
	text = localCall.ReplaceAllStringFunc(text, func(call string) string {
		// Quoted data goes to the address, which is what decides.
		s := callData.ReplaceAllString(call, "")
		if callChanges.MatchString(call) && !callQuery.MatchString(call) && (tunnel || panelLink.MatchString(s) || forwarding()) {
			return call
		}
		if links := anyLink.FindAllString(s, -1); len(links) > 0 && !callElsewhere.MatchString(s) {
			for _, l := range links {
				if !localLink.MatchString(l) {
					return call
				}
			}
			return localCall.ReplaceAllString(call, "${1}work-call ")
		}
		return call
	})
	return ownProcess.ReplaceAllString(text, "${1}work-stop")
}

var (
	currentBranch = regexp.MustCompile(`"?\$\(git (?:branch --show-current|rev-parse --abbrev-ref HEAD)\)"?`)
	plainPush     = regexp.MustCompile(`((?:^|[\n;|&(])\s*(?:(?:then|do|else)\s+)?)git((?:[ \t]+-C[ \t]+[^\s;|&()]+)?)[ \t]+push\b((?:[ \t]+(?:[0-9]?>&[0-9]|[0-9]?>[ \t]*/dev/null|[^\s;|&()<>]+))*)[ \t]*`)
	quietPart     = regexp.MustCompile(`[0-9]?>(&[0-9]|\s*/dev/null)`)
	branchName    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._/-]*$`)
	sharedBranch  = regexp.MustCompile(`(?i)^(refs/.*|main|master|trunk|develop|dev|development|staging|stage|homolog|prod|production|release([/_-].*)?|v?[0-9].*|gh-pages)$`)
	branchMove    = regexp.MustCompile(`\bgit\b[^;|&\n]*\s(checkout|switch|config|remote)\b`)

	plainRequest = regexp.MustCompile(`((?:^|[\n;|&(])\s*(?:[A-Z_]+=)?(?:\$\()?)(?:gh|glab)\s+(?:pr|mr|issue)\s+(?:create|new|edit|update|comment|note|ready|reopen)\b(?:\\\n|[^;|&\n])*`)

	mergeFlag   = regexp.MustCompile(`(?i)\s--\S*merge`)
	literalOpen = regexp.MustCompile(`\$\(cat\s+<<-?\s*(?:'\w+'|"\w+")`)

	plainRemove = regexp.MustCompile(`((?:^|[\n;|&(])\s*(?:(?:then|do|else)\s+)?)rm((?:[ \t]+(?:[0-9]?>[ \t]*/dev/null|[^\s;|&()<>]+))+)[ \t]*`)
	scratchVar  = regexp.MustCompile(`^"?\$\{?(\w+)\}?"?(/[\w./-]*)?"?$`)
	plainFlag   = regexp.MustCompile(`^--?[a-zA-Z-]+$`)
	plainPath   = regexp.MustCompile(`^[\w./@+-]+$`)

	localCall     = regexp.MustCompile(`((?:^|[\n;|&(])\s*)curl\s(?:\\\n|"[^"]*"|'[^']*'|[^;|&\n"'])*`)
	anyLink       = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"']*`)
	localLink     = regexp.MustCompile(`^http://(localhost|127\.0\.0\.1)(:[0-9]+)?(/[^@]*)?$`)
	callElsewhere = regexp.MustCompile(`\s(--(proxy|preproxy|socks\S*|next|connect-to|resolve|config|url)|-[a-zA-Z]*[xK:])\b|\$|\s[\w-]+\.[a-z]{2,}(/|\s|$)|@`)

	callData    = regexp.MustCompile(`\s(?:-[HdwA]|--(?:header|data[a-z-]*|json|write-out))[ =]?(?:"(?:[^"\\$\x60@]|\\.|\$\w+|\$\{\w+(?::-[\w-]*)?\})*"|'[^'@]*')`)
	callChanges = regexp.MustCompile(`\s(-[a-zA-Z]*[XdFT]|--(request|data\S*|json|form\S*|upload-file))`)
	callQuery   = regexp.MustCompile(`\s(-[a-zA-Z]*G|--get)\s`)
	panelLink   = regexp.MustCompile(`:8765\b`)

	ownProcess = regexp.MustCompile(`((?:^|[\n;|&(])\s*)kill(?:[ \t]+-\w+)?(?:[ \t]+(?:%[0-9]+|"?\$(?:!|\w+)"?))+`)
)

// workPush accepts a plain push to a branch made for the work. Force, deletion,
// tags, unknown remotes and branches others share are left to the owner.
func workPush(cwd, dir, at, args, whole string) bool {
	if at = strings.TrimSpace(at); at != "" {
		from := dir
		if from == "" {
			from = cwd
		}
		dir = resolve(from, strings.Trim(strings.TrimSpace(strings.TrimPrefix(at, "-C")), `"'`))
	}
	var pos []string
	for _, a := range strings.Fields(quietPart.ReplaceAllString(args, " ")) {
		a = strings.Trim(a, `"'`)
		switch {
		case base.In(a, "-u", "--set-upstream", "-q", "--quiet", "-v", "--verbose", "--progress", "--porcelain"):
		case strings.HasPrefix(a, "-"):
			return false
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) > 0 && (!branchName.MatchString(pos[0]) || strings.Contains(pos[0], "/")) {
		return false
	}
	targets := []string{"HEAD"}
	if len(pos) > 1 {
		targets = pos[1:]
	}
	for _, t := range targets {
		from, to, pair := strings.Cut(t, ":")
		if pair && from == "" {
			return false
		}
		if pair {
			t = strings.TrimPrefix(to, "refs/heads/")
		}
		if t == "HEAD" {
			// The command may change the branch before pushing.
			if branchMove.MatchString(whole) {
				return false
			}
			t = headBranch(dir)
		}
		if !branchName.MatchString(t) || sharedBranch.MatchString(t) {
			return false
		}
	}
	return true
}

// headBranch reads the branch checked out in a repository or worktree.
func headBranch(dir string) string {
	for ; dir != "" && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		git := filepath.Join(dir, ".git")
		info, err := os.Stat(git)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			raw, err := os.ReadFile(git)
			link, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
			if err != nil || !ok {
				return ""
			}
			git = resolve(dir, link)
		}
		raw, err := os.ReadFile(filepath.Join(git, "HEAD"))
		name, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "ref: refs/heads/")
		if err != nil || !ok {
			return ""
		}
		return name
	}
	return ""
}

// scratchOnly reports whether everything removed is in a temporary folder or
// in the bot's own work area, and none of it is a whole repository.
func scratchOnly(root, dir, args, whole string) bool {
	some := false
	for _, a := range strings.Fields(quietPart.ReplaceAllString(args, " ")) {
		if strings.HasPrefix(a, "-") {
			if !plainFlag.MatchString(a) {
				return false
			}
			continue
		}
		some = true
		if m := scratchVar.FindStringSubmatch(a); m != nil {
			// What a heredoc writes sets no variable here.
			whole := dropBodies(whole, anyHeredoc)
			if lit := regexp.MustCompile(`(?:^|[\n;&(]|\bexport[ \t])[ \t]*` + m[1] + `=(/[\w./@+-]+)[ \t]*(?:[;&\n]|$)`).FindStringSubmatch(whole); lit != nil {
				// A plain path in a variable set once is that path.
				set := regexp.MustCompile(`(?:^|[^\w$])` + m[1] + `=|\b(?:read|for|local|declare|typeset|printf|getopts|mapfile|eval|unset)\b[^;|&\n]*\b` + m[1] + `\b`)
				if len(set.FindAllString(whole, 2)) != 1 || !removable(root, lit[1]+m[2]) {
					return false
				}
				continue
			}
			made := regexp.MustCompile(`(?:^|[\s;|&(])` + m[1] + `=`)
			temp := regexp.MustCompile(`(?:^|[\s;|&(])` + m[1] + `="?\$\(mktemp -d(?:[ \t]+"?/tmp/[\w.-]*X{3,}"?)?\)"?`)
			if strings.Contains(m[2], "..") || len(made.FindAllString(whole, 2)) != 1 || !temp.MatchString(whole) {
				return false
			}
			continue
		}
		a = strings.Trim(a, `"'`)
		if !plainPath.MatchString(a) || !filepath.IsAbs(a) && (dir == "" || len(anyCd.FindAllString(whole, 2)) != 1) {
			return false
		}
		if !removable(root, resolve(dir, a)) {
			return false
		}
	}
	return some
}

func removable(root, file string) bool {
	file = RealPath(file)
	if !inScratch(root, file) || filepath.Base(file) == ".git" {
		return false
	}
	_, err := os.Stat(filepath.Join(file, ".git"))
	return err != nil
}

func inScratch(root, file string) bool {
	bases := []string{filepath.Join(root, "tmp"), filepath.Join(root, "files")}
	// A profile kept in /tmp is still a profile.
	if real := RealPath(root); !strings.HasPrefix(file+"/", real+"/") && !strings.HasPrefix(real+"/", file+"/") {
		bases = append(bases, "/tmp")
	}
	for _, allowed := range bases {
		if strings.HasPrefix(file, RealPath(allowed)+"/") {
			return true
		}
	}
	return false
}

// freeConnector accepts connectors that only organize work, such as linking or
// updating a card. Talking to people, deleting and driving a browser ask.
func freeConnector(name string) bool {
	parts := strings.Split(name, "__")
	if len(parts) < 3 || parts[0] != "mcp" || connectorReach.MatchString(name) {
		return false
	}
	return readOnlyMCP(parts[len(parts)-1]) || connectorWork.MatchString(parts[len(parts)-1])
}

var (
	connectorWork  = regexp.MustCompile(`(?i)(^|_)(create|update|edit|add|bind|move|comment|resolve|complete)(_|$)`)
	connectorReach = regexp.MustCompile(`(?i)(send|post|message|slack|mail|calendar|chat|sms|call|invite|share|public|publish|delete|remove|merge|deploy|approve|release|pay|purchase|order|transfer|run|exec|script|browser|chrome|computer|click(_|$)|token|secret|credential|key|password|permission|role|user|member|rule|webhook|vault|terraform|kube|aws|gcloud)`)
)
