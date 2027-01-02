package rules

import (
	"net/url"
	"regexp"
	"strings"

	"murilinho/internal/base"
)

// Reads recognised by their form alone, without asking the gate model. A rule
// here must hold for any argument: when in doubt the command goes to the gate.

var (
	timeLimit  = regexp.MustCompile(`^[0-9]{1,5}[smh]?$`)
	shortSleep = regexp.MustCompile(`^[0-9]{1,3}$`)
	readerEnv  = regexp.MustCompile(`^(TZ|LANG|LC_ALL|NO_COLOR|AWS_PROFILE|AWS_REGION|AWS_DEFAULT_REGION)=[A-Za-z0-9._/-]*$`)
	apiPath    = regexp.MustCompile(`^/?[A-Za-z][A-Za-z0-9_./%?=&:,+-]*$`)
	apiPrivate = regexp.MustCompile(`(?i)(graphql|variable|secret|token|credential|password|hook|trigger|integration|service|runner|key|terraform|export|archive|\.env)`)
	awkDanger  = regexp.MustCompile("(?i)(system|getline|environ|argv|argc|close|fflush|include|load|extension|[|<>@`])")
	sedFlags   = regexp.MustCompile(`^[gIip0-9]*$`)
)

// unwrap removes what only changes how long or in which locale a read runs.
func unwrap(cmd []shellWord) []shellWord {
	for len(cmd) > 1 && !cmd[0].glob && readerEnv.MatchString(cmd[0].text) {
		cmd = cmd[1:]
	}
	if len(cmd) > 2 && cmd[0].text == "timeout" && timeLimit.MatchString(cmd[1].text) && cmd[2].text != "cd" {
		return cmd[2:]
	}
	return cmd
}

func onlyFlags(args []string, allowed ...string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "-") && !base.In(a, allowed...) {
			return false
		}
	}
	return true
}

// readOnlyAPI accepts one GET of an address inside the service. Answers that
// may carry a credential, such as the variables of a pipeline, always ask.
func readOnlyAPI(name string, args []string) bool {
	address := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--paginate":
		case name == "gh" && base.In(a, "--jq", "-q") && i+1 < len(args):
			i++ // checked by jqReads
		case strings.HasPrefix(a, "-") || address != "":
			return false
		default:
			address = a
		}
	}
	plain, err := url.PathUnescape(address)
	return err == nil && apiPath.MatchString(address) && !strings.Contains(plain, "//") && !strings.Contains(plain, "%") && !strings.Contains(plain, "..") &&
		!apiPrivate.MatchString(plain) && !secretPath.MatchString(strings.SplitN(plain, "?", 2)[0])
}

// jqReads refuses the filters of gh that could print its environment.
func jqReads(args []string) bool {
	for i, a := range args {
		value := ""
		switch {
		case strings.HasPrefix(a, "--jq="), strings.HasPrefix(a, "-q"), strings.HasPrefix(a, "--template="):
			value = a
		case i > 0 && base.In(args[i-1], "--jq", "-q"):
			value = a
		}
		if strings.Contains(strings.ToLower(value), "env") {
			return false
		}
	}
	return true
}

// readOnlySed accepts plain substitutions printed to the output.
func readOnlySed(args []string) bool {
	seen, rest := false, []string{}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case base.In(a, "-E", "-r", "-n"):
		case a == "-e" && i+1 < len(args):
			if i++; !sedSubstitution(args[i]) {
				return false
			}
			seen = true
		case strings.HasPrefix(a, "-"):
			return false
		default:
			rest = append(rest, a)
		}
	}
	return seen || len(rest) > 0 && sedSubstitution(rest[0])
}

func sedSubstitution(script string) bool {
	if len(script) < 4 || script[0] != 's' || !strings.ContainsRune("/#|,", rune(script[1])) || strings.ContainsAny(script, "\n\r") {
		return false
	}
	parts := strings.Split(script[2:], script[1:2])
	return len(parts) == 3 && sedFlags.MatchString(parts[2])
}

func readOnlyAwk(args []string) bool {
	if len(args) > 0 && strings.HasPrefix(args[0], "-F") {
		if args[0] == "-F" {
			args = args[1:]
		}
		if len(args) > 0 {
			args = args[1:]
		}
	}
	return len(args) > 0 && len(positional(args)) == len(args) && !awkDanger.MatchString(args[0])
}

func gitGrep(args []string) bool {
	return !shortFlag(args, "Of") && onlyLong(args, "--line-number", "--ignore-case", "--files-with-matches", "--name-only", "--count", "--cached", "--word-regexp", "--fixed-strings", "--extended-regexp", "--perl-regexp", "--heading", "--break", "--no-color", "--and", "--or", "--not")
}

// onlyLong lists the long options by name: git also accepts abbreviations.
func onlyLong(args []string, allowed ...string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "--") && a != "--" && !base.In(a, allowed...) {
			return false
		}
	}
	return true
}

func helmReads(args []string) bool {
	for len(args) > 1 && base.In(args[0], "--kube-context", "-n", "--namespace") {
		args = args[2:]
	}
	if len(args) == 0 || !base.In(args[0], "list", "ls", "history", "version") {
		return false
	}
	for _, a := range args {
		if anyPrefix([]string{a}, "--kube", "--post-renderer") && a != "--kube-context" {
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
		case base.In(a, "-m", "-A", "-B", "-C", "-g", "-t", "-T", "-d"):
			i++
		case a == "-e":
			pattern = true
			i++
		case strings.HasPrefix(a, "--regexp="):
			pattern = true
		case strings.HasPrefix(a, "--") && !strings.Contains(a, "="):
			known = known && base.In(a, "--recursive", "--files-with-matches", "--line-number", "--ignore-case", "--count", "--no-heading", "--hidden", "--color")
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
		return len(args) == 0 || len(args) == 1 && base.In(args[0], "aux", "-ef", "-A")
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
		return base.In(first, "version")
	case "node", "npm", "terraform", "tofu", "python3", "claude", "codex":
		return len(args) == 1 && base.In(args[0], "--version", "version")
	case "kubectl":
		return readOnlyKubectl(args)
	case "docker":
		return base.In(first, "ps", "images")
	case "gh":
		if !jqReads(args) {
			return false
		}
		if len(args) > 1 && args[0] == "api" {
			return readOnlyAPI(name, args[1:])
		}
		return !anyPrefix(args, "-w", "--web") && (first == "run" && second == "watch" || base.In(first, "pr", "issue", "run", "release", "repo", "workflow") && base.In(second, "view", "list", "diff", "checks", "status") || first == "search")
	case "glab":
		if len(args) > 1 && args[0] == "api" {
			return readOnlyAPI(name, args[1:])
		}
		return !anyPrefix(args, "-w", "--web") && base.In(first, "mr", "issue", "ci") && base.In(second, "view", "list", "diff", "status")
	case "aws":
		if anyPrefix(args, "--endpoint", "--cli-", "--no-verify") {
			return false
		}
		return len(args) > 1 && !strings.HasPrefix(args[0], "-") && (args[0] == "s3" && args[1] == "ls" || args[0]+" "+args[1] == "sts get-caller-identity" || !base.In(args[0], "ssm", "secretsmanager", "lambda") && (strings.HasPrefix(args[1], "describe-") || strings.HasPrefix(args[1], "list-")))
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
		return len(rest) == 2 && base.In(rest[0], "-p", "-t", "-s", "-e")
	case "show-ref", "for-each-ref", "cherry", "check-ignore":
		return true
	case "ls-remote":
		pos := positional(rest)
		return len(pos) > 0 && base.In(pos[0], "origin", "upstream") && onlyFlags(rest, "-h", "-t", "-q", "--heads", "--tags", "--refs", "--symref")
	case "branch":
		for _, a := range rest {
			if !base.In(a, "-a", "-r", "-v", "-vv", "--list", "--show-current", "--all", "--remotes") {
				return false
			}
		}
		return true
	case "remote":
		return len(rest) == 0 || len(rest) == 1 && rest[0] == "-v"
	case "tag":
		return len(rest) == 0 || base.In(rest[0], "-l", "--list")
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
		case base.In(a, "-q", "--quiet", "--no-tags"):
		case strings.HasPrefix(a, "-"):
			return false
		case !remote:
			if remote = base.In(a, "origin", "upstream"); !remote {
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
		if base.In(a, "-n", "--namespace", "--context") {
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
			return len(rest) == 1 && base.In(rest[0], "get-contexts", "current-context", "get-clusters")
		}
		if len(rest) > 0 && a == "rollout" {
			return base.In(rest[0], "status", "history")
		}
		if len(rest) > 1 && a == "argo" && rest[0] == "rollouts" {
			return base.In(rest[1], "get", "list", "status", "version")
		}
		if len(rest) > 1 && a == "auth" {
			return rest[0] == "can-i"
		}
		return base.In(a, "get", "describe", "logs", "top", "version", "explain", "api-resources", "wait")
	}
	return false
}
