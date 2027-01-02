package rules

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"murilinho/internal/base"
)

var sensitiveText = regexp.MustCompile(`(?i)(xox[baprs]-|xapp-|sk-[a-z0-9_-]{12,}|(?:AKIA|ASIA)[A-Z0-9]{16}|eyJ[\w-]+\.[\w-]+|(?:bearer|basic)\s+\S|(?:authorization|cookie|x-[a-z0-9-]+-auth|token|secret|credential[s]?|password|passwd|pwd|senha|api[_-]?key|private[_-]?key)["']?\s*[:=]|--[\w-]*(?:auth|token|pass|secret|key)\s|-----BEGIN .*PRIVATE KEY|https?://[^\s"'<>]*[?@#]|\.(?:fill|setValue|paste|typeText|typeCharacters|pressSequentially)\s*\(|\[DADO SENSÍVEL OCULTO\])`)
var opaqueText = regexp.MustCompile("[a-zA-Z0-9_+/=-]{20,}")
var anyDigit = regexp.MustCompile("[0-9]")
var anyLetter = regexp.MustCompile("[a-zA-Z]")

// CredentialShape is the form of the keys of known services, so a match is
// almost certainly a credential.
var CredentialShape = regexp.MustCompile(`xox[abeprs]-[A-Za-z0-9-]{10,}|xapp-[A-Za-z0-9-]{10,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{15,}|hv[sb]\.[A-Za-z0-9_-]{20,}|sk-[A-Za-z0-9_-]{20,}|(?:AKIA|ASIA)[A-Z0-9]{16}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.|-----BEGIN [A-Z ]*PRIVATE KEY`)

// TextLimit is the longest action, in characters, that can still be shown.
const TextLimit = 12000
const previewLimit = 600

var maskedSpan = regexp.MustCompile(`(?:` + sensitiveText.String() + `)\s*[^\s"',;]*`)
var secretKey = regexp.MustCompile(`(?i)(token|secret|credential|password|passwd|senha|api[_-]?key|private[_-]?key|authorization|cookie)`)
var plainID = regexp.MustCompile(`^(?:[0-9a-f]{7,40}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})$`)

// A slash also occurs in encoded keys. Mixed case with digits stays hidden.
func pathLike(v string) bool {
	return strings.Contains(v, "/") && !strings.ContainsAny(v, "+=") && (v == strings.ToLower(v) || !anyDigit.MatchString(v))
}

// MaskText hides what looks like a credential and says whether it hid any.
func MaskText(s string) (string, bool) {
	if strings.Contains(s, "PRIVATE KEY") {
		return "[oculto]", true
	}
	out := maskedSpan.ReplaceAllString(s, "[oculto]")
	out = opaqueText.ReplaceAllStringFunc(out, func(v string) string {
		if plainID.MatchString(v) || pathLike(v) || len(v) < 48 && !(anyDigit.MatchString(v) && anyLetter.MatchString(v)) {
			return v
		}
		return "[oculto]"
	})
	return out, out != s
}

// MaskValue prepares what the owner sees. The provider always receives the
// original arguments, so any difference must be visible in the label.
func MaskValue(key string, v any, limit int) (any, bool) {
	switch x := v.(type) {
	case nil, bool, float64, int, json.Number:
		return x, false
	case string:
		if secretKey.MatchString(key) && x != "" {
			return "[oculto]", true
		}
		out, hidden := MaskText(x)
		if n := utf8.RuneCountInString(out); limit > 0 && n > limit {
			out = string([]rune(out)[:limit]) + fmt.Sprintf("… [+%d caracteres]", n-limit)
			hidden = true
		}
		return out, hidden
	case []any:
		out, hidden := make([]any, len(x)), false
		for i := range x {
			var h bool
			out[i], h = MaskValue(key, x[i], limit)
			hidden = hidden || h
		}
		return out, hidden
	case []Event:
		out := make([]any, len(x))
		for i := range x {
			out[i] = x[i]
		}
		return MaskValue(key, out, limit)
	}
	m := base.Map(v)
	if m == nil {
		return "[oculto]", true
	}
	out, hidden := Event{}, false
	for k, sub := range m {
		val, h := MaskValue(k, sub, limit)
		out[k] = val
		hidden = hidden || h
	}
	return out, hidden
}

func touchesSecret(detail Event) bool {
	in := base.Map(detail["input"])
	for _, c := range base.Items(detail["changes"]) {
		if secretPath.MatchString(c.Str("path")) {
			return true
		}
	}
	for _, v := range []string{detail.Str("command"), in.Str("command")} {
		if sensitiveCommand.MatchString(v) {
			return true
		}
	}
	return in.Str("file_path") != "" && secretPath.MatchString(path.Clean(in.Str("file_path")))
}

var (
	secretReader = regexp.MustCompile(`(?i)(^|[\s;|&(])(cat|head|tail|less|more|bat|strings|xxd|base64|source|cp|jq)\s+(-\S+\s+)*["']?[\w-]*(token|secret|password|senha|credentials?)["']?($|[\s;|&)])`)
	secretSource = regexp.MustCompile(`(?i)\b(glab|gh)\s+(variable|secret)|/variables\b|ssm\s+get-param|with-decryption|secretsmanager|\bdecrypt\b|\bop\s+read\b|credentials\s+generate|print-credentials`)
)

// RecordsSecret judges by text alone. It runs inside the transaction that records
// the step, so it must not touch the disk.
func RecordsSecret(item Event) bool {
	files := []string{}
	in := base.Map(item["input"])
	for _, k := range []string{"file_path", "notebook_path", "path"} {
		files = append(files, in.Str(k))
	}
	for _, c := range base.Items(item["changes"]) {
		files = append(files, c.Str("path"))
	}
	for _, command := range []string{item.Str("command"), in.Str("command"), in.Str("code"), base.Map(item["arguments"]).Str("code")} {
		text := dropFileText(command)
		if hardSecret.MatchString(text) || secretReader.MatchString(text) || secretSource.MatchString(text) {
			return true
		}
		for _, w := range commandWords(text) {
			if strings.ContainsAny(w, "/.") {
				files = append(files, w)
			}
		}
	}
	for _, f := range files {
		if f == "" || sourceFile.MatchString(f) || secretReference.MatchString(filepath.Base(f)) {
			continue
		}
		if hardSecret.MatchString(f) || secretFolder.MatchString(f) || secretPath.MatchString(filepath.Base(f)) {
			return true
		}
	}
	return false
}

// LooksSecret reports a text that may carry a credential.
func LooksSecret(s string) bool {
	if sensitiveText.MatchString(s) {
		return true
	}
	for _, x := range opaqueText.FindAllString(s, -1) {
		if len(x) >= 48 || anyDigit.MatchString(x) && anyLetter.MatchString(x) {
			return true
		}
	}
	return false
}

// Clean cuts a text, or leaves it out when it may carry a credential.
func Clean(s string, n int) string {
	if LooksSecret(s) {
		return "[Detalhe omitido por possível credencial.]"
	}
	v := []rune(s)
	if len(v) > n {
		v = v[:n]
	}
	return string(v)
}
