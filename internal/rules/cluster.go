package rules

import (
	"regexp"
	"strings"

	"murilinho/internal/base"
)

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
		out = append(out, map[bool]string{true: HeldErase, false: HeldCluster}[base.In(verb, "delete", "drain")])
	}
	for _, m := range helmCall.FindAllStringSubmatch(text, -1) {
		verb, _, local, sure := callVerb(m[1])
		renders := allFlags.MatchString(text)
		if local && !renders || sure && helmRead.MatchString(verb) && !renders {
			continue
		}
		out = append(out, map[bool]string{true: HeldErase, false: HeldCluster}[base.In(verb, "uninstall", "delete", "del", "un")])
	}
	return
}

// OnlyCluster reports whether releasing cluster changes would be enough.
func OnlyCluster(held []string) bool {
	for _, h := range held {
		if h != HeldCluster {
			return false
		}
	}
	return len(held) > 0
}
