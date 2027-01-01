package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

const (
	recordInput  = 12000
	recordOutput = 40000
	recordRaw    = 400000
	activityPage = 60
	secretNote   = "Saída não registrada: a operação pode ler um arquivo de credenciais."
	orphanNote   = "Saída não registrada: o comando que a gerou não foi capturado."
)

// The panel belongs to the owner, so a record keeps everything but the
// credential itself. These patterns add to maskText the values that tool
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
	out, _ = maskText(out)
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

func panelText(s string, n int) string {
	out, _, _ := recordPart(s, n)
	return out
}

var (
	secretReader = regexp.MustCompile(`(?i)(^|[\s;|&(])(cat|head|tail|less|more|bat|strings|xxd|base64|source|cp|jq)\s+(-\S+\s+)*["']?[\w-]*(token|secret|password|senha|credentials?)["']?($|[\s;|&)])`)
	secretSource = regexp.MustCompile(`(?i)\b(glab|gh)\s+(variable|secret)|/variables\b|ssm\s+get-param|with-decryption|secretsmanager|\bdecrypt\b|\bop\s+read\b|credentials\s+generate|print-credentials`)
)

// opensSecret judges by text alone. It runs inside the transaction that records
// the step, so it must not touch the disk.
func opensSecret(item Event) bool {
	files := []string{}
	in := obj(item["input"])
	for _, k := range []string{"file_path", "notebook_path", "path"} {
		files = append(files, in.Str(k))
	}
	for _, c := range base.Items(item["changes"]) {
		files = append(files, c.Str("path"))
	}
	for _, command := range []string{item.Str("command"), in.Str("command"), in.Str("code"), obj(item["arguments"]).Str("code")} {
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
	m := obj(v)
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
	in := obj(item["input"])
	if s := in.Str("command"); s != "" {
		return s, false
	}
	if diff := filePreview(in); diff != "" && in.Str("file_path") != "" {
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
		v, hidden := maskValue("", item[k], 0)
		if m := obj(v); typesText.MatchString(item.Str("name") + item.Str("server")) {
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
	m := obj(v)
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
	in := obj(item["input"])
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
		in = obj(item["arguments"])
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
		return panelText(name, 200)
	}
	return panelText(name+" · "+about, 200)
}

// panelRead lists the read-only routes of the activity page, for the local
// panel and for the tunnel in front of it.
var panelRead = regexp.MustCompile(`^/api/(?:activity(?:\?[\w=&%.~+*()!'-]{0,600})?|steps/[1-9][0-9]{0,17}|works(?:/[1-9][0-9]{0,17})?|metrics\?days=(?:7|14|30|90)|admin|people\?q=[\w=&%.~+*()!'-]{0,300})$`)

func panelActivity(db *sql.DB, q url.Values) (Event, error) {
	before, err := strconv.ParseFloat(q.Get("before"), 64)
	if err != nil || !(before > 0) {
		before = 1e12
	}
	job, _ := strconv.ParseInt(q.Get("job"), 10, 64)
	find, _ := cutText(strings.ToLower(strings.TrimSpace(q.Get("q"))), 100)
	kind := q.Get("kind")
	if !base.In(kind, "tool", "message", "failed", "approval") {
		kind = ""
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Each source walks back from its newest row and stops at one page.
	rows, err := store.Rows(tx, `SELECT * FROM (
 SELECT * FROM (SELECT 'step' AS type,s.id,s.job_id,s.first_seen AS at,s.updated,s.operation AS label,s.tool AS kind,
  CASE WHEN s.status='running' AND (r.id IS NULL OR r.finished IS NOT NULL) THEN 'interrupted' ELSE s.status END AS status,
  CASE WHEN p.redacted AND p.input_text LIKE '[dados sens%' THEN '' ELSE substr(coalesce(p.input_text,''),1,300) END AS preview
  FROM execution_steps s LEFT JOIN job_runs r ON r.id=s.run_id LEFT JOIN execution_payloads p ON p.run_id=s.run_id AND p.provider_id=s.provider_id
  WHERE ?4 IN ('','tool','failed') AND s.first_seen<?1 AND (?2=0 OR s.job_id=?2) AND (?4!='failed' OR s.status='failed')
  AND (?3='' OR instr(lower(s.operation),?3) OR instr(lower(substr(coalesce(p.input_text,''),1,2000)),?3)) ORDER BY s.id DESC LIMIT ?5)
 UNION ALL SELECT * FROM (SELECT 'note',id,job_id,at,at,label,kind,CASE WHEN kind='error' THEN 'failed' ELSE '' END,'' FROM progress
  WHERE kind NOT IN ('tool','heartbeat','session') AND (?4='' OR ?4='message' AND kind='message' OR ?4='failed' AND kind='error') AND at<?1 AND (?2=0 OR job_id=?2)
  AND (?3='' OR instr(lower(label),?3)) ORDER BY id DESC LIMIT ?5)
 UNION ALL SELECT * FROM (SELECT 'approval',id,job_id,created,coalesce(decided_at,created),proposal,scope,
  CASE WHEN status IN ('pending','granted') AND expires_at<=?6 THEN 'expired' ELSE status END,'' FROM task_authorizations
  WHERE ?4 IN ('','approval') AND created<?1 AND (?2=0 OR job_id=?2) AND (?3='' OR instr(lower(proposal),?3)) ORDER BY id DESC LIMIT ?5)
 ) ORDER BY at DESC,id DESC LIMIT ?5`, before, job, find, kind, activityPage, store.Now())
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.Str("type") == "approval" {
			r["label"], r["detail"] = approvalRecord(r.Str("label"))
			r["preview"] = strings.SplitN(r.Str("detail"), "\n", 2)[0]
		}
		n := 4000
		if r.Str("type") == "step" {
			n = 300
		}
		r["label"] = panelText(r.Str("label"), n)
		r["preview"] = panelText(r.Str("preview"), 300)
	}
	return Event{"items": rows, "more": len(rows) == activityPage, "now": store.Now()}, nil
}

// approvalRecord turns the stored proposal, which is the raw request of the
// engine, into the same title and input the step will have.
func approvalRecord(proposal string) (string, string) {
	p := base.Parse(proposal)
	item := Event{"type": "tool_use", "name": p["tool"], "input": p["input"]}
	switch {
	case p == nil:
		return proposal, proposal
	case p.Str("target") != "" && p["input"] == nil:
		return messageNotice(p)
	case p.Has("changes"):
		item = Event{"type": "file_change", "changes": p["changes"]}
	case p.Has("command"):
		item = Event{"type": "command_execution", "command": p["command"]}
	}
	body, _ := stepInput(item)
	if body == "" {
		body = fieldsText(p)
	}
	return stepTitle(item), panelText(body, recordInput)
}

func panelStep(db *sql.DB, id int64) (Event, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	s, err := store.One(tx, `SELECT s.id,s.job_id,s.run_id,s.operation,s.tool,s.status,s.exit_code,s.first_seen,s.updated,s.verified_at,s.verified_note,
 p.input_text AS input,p.output_text AS output,p.cwd,p.redacted,p.input_truncated,p.output_truncated,coalesce(p.note,'Comando e saída não foram gravados nesta execução.') AS note,
 p.run_id IS NOT NULL AS captured,j.motor,j.model,r.worker,r.session_id,r.finished AS run_finished
 FROM execution_steps s JOIN jobs j ON j.id=s.job_id LEFT JOIN job_runs r ON r.id=s.run_id
 LEFT JOIN execution_payloads p ON p.run_id=s.run_id AND p.provider_id=s.provider_id WHERE s.id=?`, id)
	if err != nil {
		return nil, err
	}
	if len(s) == 0 {
		return nil, sql.ErrNoRows
	}
	for _, k := range []string{"captured", "redacted", "input_truncated", "output_truncated"} {
		s[k] = store.Flag(s[k])
	}
	s["operation"] = panelText(s.Str("operation"), 1000)
	s["input"], s["output"] = panelText(s.Str("input"), recordInput), panelText(s.Str("output"), recordOutput)
	return s, nil
}
