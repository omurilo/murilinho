package rules

import (
	"regexp"
	"strings"
)

var sensitiveCommand = regexp.MustCompile(`(?i)(\.env\b|\.npmrc|\.netrc|auth\.json|\.ssh/|\.aws/credentials|\b(token|app_token|bot_token|credentials|printenv)\b|vault\s+(read|kv|token)|security\s+find-.*password|aws\s+configure\s+get|os\.environ|process\.env|cua\.|getAXState|domSnapshot|\.screenshot\(|getScreenshot|emitImage|emitAudio)`)

// These always reach the owner, whatever the model says.
var alwaysAsks = append([]*regexp.Regexp{
	regexp.MustCompile(`(^|[\s;|&(\x60"'])git(\s+-C\s+\S+|\s+-\S+)*\s+(push|merge|rebase|reset|commit|checkout|switch|restore|clean|cherry-pick|revert|am|apply|pull|rm|mv|config|filter-branch|update-ref)([\s;|&)]|$)`),
	regexp.MustCompile(`(^|[\n;|&(\x60]|\b(sudo|xargs|then|do|else|exec|env|time|nohup)\s)\s*(sudo|rm|rmdir|mv|dd|chmod|chown|ssh|scp|sftp|rsync|eval|launchctl|kill|pkill|killall|crontab|security|terraform|tofu|helm|flashctl|vault|argocd)\s`),
	recording, panelLogin,
}, outward...)

// Listening to the room or to a call is never ordinary work.
var recording = regexp.MustCompile(`(?i)\bescuta["']?\s+["']?(record|gravar|open|abrir)\b|(^|[\n;|&(/\s])(parec|parecord|pw-record|pw-cat|arecord)\s|\b(ffmpeg|sox|rec|gst-launch-1\.0)\b[^\n;|&]*(pulse|alsa|avfoundation|coreaudio)`)

// panelLogin changes who may speak as the owner in the panel.
var panelLogin = regexp.MustCompile(`(?i)\bmurilinho["']?\s+["']?(panel|painel)\b`)

// Changes on other systems. A conversation release does not cover them either.
var (
	remoteChange = regexp.MustCompile(`(^|[\s;|&(\x60"'])(gh|glab)\s+\S+\s+(merge|create|new|edit|update|close|delete|comment|note|review|approve|ready|reopen|rerun|retry|cancel|run|play|enable|disable|set|upload|lock|unlock|transfer|archive|fork|sync)([\s;|&)]|$)`)
	apiChange    = regexp.MustCompile(`(^|[\s;|&(\x60"'])(gh|glab)\s+api(\s[^;|&\n]*)?(\s-(X|f|F)|\s--(method|field|raw-field|input|form))`)
	messageCall  = regexp.MustCompile(`(?i)(slack\.com|discord\.com/api|api\.telegram\.org|\bsendmail\b|\bosascript\b)`)
	kubeChange   = regexp.MustCompile(`(^|[\s;|&(\x60"'])kubectl(\s[^;|&\n]*)?\s(apply|create|delete|edit|patch|replace|scale|set|rollout|exec|cp|drain|cordon|uncordon|taint|label|annotate|run|expose|autoscale|port-forward|proxy)([\s;|&)]|$)`)
)

var outward = []*regexp.Regexp{remoteChange, apiChange, messageCall, kubeChange}

// AlwaysAsks reports a command that no evaluator may spare from the owner.
func AlwaysAsks(command string) bool {
	if sensitiveCommand.MatchString(command) {
		return true
	}
	for _, w := range strings.FieldsFunc(command, func(r rune) bool { return strings.ContainsRune(" \t\n\"'`=:;|&()<>,{}@", r) }) {
		if secretPath.MatchString(w) {
			return true
		}
	}
	for _, p := range alwaysAsks {
		if p.MatchString(command) {
			return true
		}
	}
	return false
}
