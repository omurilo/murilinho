// Package activity keeps what the engine did in a request, step by step, and
// shows it in the panel. Everything goes through the mask before it is stored
// or shown. Labels for Slack never carry a piece of the command.
package activity

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/rules"
)

// Event is a JSON object, as the engine reports it.
type Event = base.Object

// object never returns nil, so an argument that is not an object prints as {}.
func object(v any) Event {
	if m := base.Map(v); m != nil {
		return m
	}
	return Event{}
}

const (
	recordInput  = 12000
	recordOutput = 40000
	recordRaw    = 400000
	activityPage = 60
	SecretNote   = "Saída não registrada: a operação pode ler um arquivo de credenciais."
	OrphanNote   = "Saída não registrada: o comando que a gerou não foi capturado."
)

// The panel belongs to the owner, so a record keeps everything but the
// credential itself. These patterns add to rules.MaskText the values that tool
// output carries in quotes, in name/value pairs and inside addresses.
var (
	keyedSecret = regexp.MustCompile(`(?i)([\w.-]*(?:token|secret|credentials?|password|passwd|pwd|senha|authorization|cookie|[_-]key|apikey|privatekey|accesskey|-auth)\\*["']?\s*(?::=|[:=]+)\s*)(?:(?:bearer|basic)\s+)?(\\+"[^"\\]*\\+"|"(?:[^"\\]|\\.)*"|'[^']*'|[^\s"',;}\]]+)`)
	namedSecret = regexp.MustCompile(`(?i)(name\\*["']?\s*[:=]\s*\\*["']?[\w.-]*(?:token|secret|credential|password|passwd|senha|key)[\w.-]*\\*["']?\s*,?\s*\\*["']?value\\*["']?\s*[:=]\s*)(\\+"[^"\\]*\\+"|"(?:[^"\\]|\\.)*"|'[^']*'|[^\s,}]+)`)
	addressPass = regexp.MustCompile(`(\w+://[^\s/:@"']*:)[^\s@"']+@`)
)

func recordText(s string) (string, bool) {
	out := namedSecret.ReplaceAllString(s, "${1}[oculto]")
	out = keyedSecret.ReplaceAllString(out, "${1}[oculto]")
	out = addressPass.ReplaceAllString(out, "${1}[oculto]@")
	out, _ = rules.MaskText(out)
	return out, out != s
}

func cutText(s string, n int) (string, bool) {
	if r := []rune(s); len(r) > n {
		return string(r[:n]), true
	}
	return s, false
}

// recordPart masks before cutting, so a credential split by the limit does not
// lose the shape that gives it away.
func recordPart(s string, n int) (string, bool, bool) {
	raw := len(s) > recordRaw
	if raw {
		s = strings.ToValidUTF8(s[:recordRaw], "")
	}
	out, hidden := recordText(s)
	out, cut := cutText(out, n)
	return out, hidden, cut || raw
}

// Text hides credentials and then cuts, for anything shown in the panel.
func Text(s string, n int) string {
	out, _, _ := recordPart(s, n)
	return out
}

// typesText marks calls whose text goes straight into a page or an app: a
// password typed there has no shape that a pattern could recognize.
var typesText = regexp.MustCompile(`(?i)(chrome|computer|browser|playwright)`)

func plainJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if enc.Encode(v) != nil {
		return ""
	}
	return strings.TrimSpace(b.String())
}

// fieldsText lays arguments out one per line, with real line breaks.
func fieldsText(v any) string {
	m := object(v)
	if len(m) == 0 {
		return plainJSON(v)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := []string{}
	for _, k := range keys {
		s, ok := m[k].(string)
		if !ok {
			s = plainJSON(m[k])
		}
		sep := " "
		if strings.Contains(s, "\n") {
			sep = "\n"
		}
		out = append(out, k+":"+sep+s)
	}
	return strings.Join(out, "\n")
}

func stepInput(item Event) (string, bool) {
	if s := item.Str("command"); s != "" {
		return s, false
	}
	in := object(item["input"])
	if s := in.Str("command"); s != "" {
		return s, false
	}
	if diff := FilePreview(in); diff != "" && in.Str("file_path") != "" {
		return in.Str("file_path") + diff, false
	}
	for _, k := range []string{"changes", "input", "arguments", "query"} {
		if !item.Has(k) {
			continue
		}
		if s, ok := item[k].(string); ok {
			return s, false
		}
		if k == "changes" {
			out := []string{}
			for _, c := range base.Items(item[k]) {
				out = append(out, fieldsText(c))
			}
			return strings.Join(out, "\n\n"), false
		}
		v, hidden := rules.MaskValue("", item[k], 0)
		if m := object(v); typesText.MatchString(item.Str("name") + item.Str("server")) {
			for _, f := range []string{"text", "value"} {
				if m.Has(f) {
					m[f], hidden = "[oculto]", true
				}
			}
			v = m
		}
		return fieldsText(v), hidden
	}
	return "", false
}

// outputText unwraps the blocks a tool answers with. Screens stay out.
func outputText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		out := []string{}
		for _, b := range x {
			out = append(out, outputText(b))
		}
		return strings.Join(out, "\n")
	}
	m := object(v)
	switch {
	case m.Str("type") == "image":
		return "[imagem não registrada]"
	case m.Str("type") == "text":
		return m.Str("text")
	case m["content"] != nil:
		return outputText(m["content"])
	}
	return plainJSON(v)
}

func stepOutput(item Event) string {
	if s := item.Str("aggregated_output"); s != "" {
		return s
	}
	for _, k := range []string{"result", "content", "error"} {
		if item.Has(k) {
			return outputText(item[k])
		}
	}
	return ""
}

// stepTitle names a step by what it does: the reason the engine gave, or the
// command, file or search itself.
func stepTitle(item Event) string {
	name, about := "", ""
	in := object(item["input"])
	switch item.Str("type") {
	case "command_execution":
		name, about = "Shell", item.Str("command")
	case "file_change":
		name = "Arquivos"
		files := []string{}
		for _, c := range base.Items(item["changes"]) {
			files = append(files, c.Str("path"))
		}
		about = strings.Join(files, ", ")
	case "web_search":
		name, about = "Pesquisa", item.Str("query")
	case "mcp_tool_call":
		name = strings.Trim(item.Str("server")+" · "+item.Str("tool"), " ·")
		in = object(item["arguments"])
	default:
		name = item.Str("name")
		if p := strings.SplitN(name, "__", 3); len(p) == 3 && p[0] == "mcp" {
			name = p[1] + " · " + p[2]
		}
	}
	if name == "" {
		name = "Ferramenta"
	}
	for _, k := range []string{"description", "command", "file_path", "notebook_path", "path", "pattern", "query", "url", "skill", "subject", "action"} {
		if about == "" {
			about = in.Str(k)
		}
	}
	about = strings.Join(strings.Fields(about), " ")
	if about == "" {
		return Text(name, 200)
	}
	return Text(name+" · "+about, 200)
}

// FilePreview shows what an edit removes and adds, or what a new file holds.
func FilePreview(in Event) string {
	mark := func(sign, text string) string {
		if text == "" {
			return ""
		}
		return "\n" + sign + strings.ReplaceAll(strings.TrimSuffix(text, "\n"), "\n", "\n"+sign)
	}
	out := mark("- ", in.Str("old_string")) + mark("+ ", in.Str("new_string"))
	if out == "" {
		out = mark("+ ", in.Str("content"))
	}
	if out != "" {
		out = "\n" + out
	}
	return out
}
