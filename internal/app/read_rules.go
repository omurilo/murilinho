package app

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
