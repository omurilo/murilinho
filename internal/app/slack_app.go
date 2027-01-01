package app

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"murilinho/internal/base"

	"golang.org/x/term"
)

//go:embed assets/slack-manifest.json
var slackManifest []byte

var slackAPI = "https://slack.com/api/"
var slackAppID = regexp.MustCompile("^A[A-Z0-9]{5,}$")

const slackApps = "https://api.slack.com/apps"

func appManifest(name string) (Event, error) {
	var m Event
	if err := json.Unmarshal(slackManifest, &m); err != nil {
		return nil, err
	}
	name = strings.Join(strings.Fields(name), " ")
	if name != "" {
		if utf8.RuneCountInString(name) > 35 {
			return nil, errors.New("use um nome de até 35 caracteres")
		}
		base.Map(m["display_information"])["name"] = name
		base.Map(base.Map(m["features"])["bot_user"])["display_name"] = name
	}
	return m, nil
}

// configCall uses the short-lived configuration token. It is typed by the
// owner, kept only in memory and never reaches the profile, logs or argv.
func configCall(ctx context.Context, credential []byte, method string, params url.Values) (Event, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, slackAPI+method, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, errors.New("slack:request")
	}
	req.Header.Set("Authorization", "Bearer "+string(bytes.TrimSpace(credential)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := slackHTTP.Do(req)
	if err != nil {
		return nil, errors.New("slack:network")
	}
	defer resp.Body.Close()
	return decodeSlack(resp)
}

func saveCredential(root, name string, value []byte) error {
	f, err := os.OpenFile(filepath.Join(root, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(bytes.TrimSpace(value))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// createApp returns the app ID and whether Slack also issued the Socket Mode
// credential. The client secret in the response is not needed and is dropped.
func createApp(ctx context.Context, root, name string, credential []byte) (string, bool, error) {
	m, err := appManifest(name)
	if err != nil {
		return "", false, err
	}
	if base.Exists(filepath.Join(root, "app_token")) || base.Exists(filepath.Join(root, "slack-app.json")) {
		return "", false, errors.New("este perfil já tem um app. Use app update")
	}
	r, err := configCall(ctx, credential, "apps.manifest.create", url.Values{"manifest": {base.JSON(m)}, "generate_app_token": {"true"}})
	if err != nil {
		return "", false, manifestProblem(r, err)
	}
	id := r.Str("app_id")
	if !slackAppID.MatchString(id) {
		return "", false, errors.New("o Slack não confirmou o app. Confira em " + slackApps)
	}
	// Record the ID first: a later failure must not lead to a second app.
	if err = watchSave(filepath.Join(root, "slack-app.json"), Event{"app_id": id}); err != nil {
		return id, false, err
	}
	issued := []byte(r.Str("app_token"))
	defer clear(issued)
	if !bytes.HasPrefix(issued, []byte("xapp-")) {
		return id, false, nil
	}
	return id, true, saveCredential(root, "app_token", issued)
}

func manifestProblem(r Event, err error) error {
	hint := map[string]string{
		"invalid_auth": "token de configuração inválido", "token_expired": "token de configuração vencido. Gere outro", "not_allowed_token_type": "use o token de configuração, que começa com xoxe",
		"app_not_owned_by_manager_app": "a sua conta não administra este app", "ratelimited": "limite do Slack. Aguarde um minuto",
	}[r.Str("error")]
	if hint == "" {
		hint = err.Error()
	}
	for _, item := range base.Items(r["errors"]) {
		hint += "\n- " + base.SafeText(item.Str("pointer")+" "+item.Str("message"), 200)
	}
	return errors.New(hint)
}

func stringList(v any) (out []string) {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	}
	return
}
func childMap(e Event, key string) Event {
	child := base.Map(e[key])
	if child == nil {
		child = Event{}
	}
	e[key] = child
	return child
}

// mergeManifest only adds. The API replaces the whole manifest, so everything
// already configured by the owner must be sent back unchanged.
func mergeManifest(current Event) ([]string, error) {
	want, err := appManifest("")
	if err != nil {
		return nil, err
	}
	var added []string
	union := func(have, need Event, key, label string) {
		list := stringList(have[key])
		for _, v := range stringList(need[key]) {
			if !slices.Contains(list, v) {
				list = append(list, v)
				added = append(added, label+" "+v)
			}
		}
		have[key] = list
	}
	features := childMap(current, "features")
	if home := childMap(features, "app_home"); home["home_tab_enabled"] != true {
		home["home_tab_enabled"] = true
		added = append(added, "aba Home")
	}
	shortcuts := base.Items(features["shortcuts"])
	for _, item := range base.Items(obj(want["features"])["shortcuts"]) {
		if len(shortcuts) < 5 && !slices.ContainsFunc(shortcuts, func(e Event) bool { return e.Str("callback_id") == item.Str("callback_id") }) {
			shortcuts = append(shortcuts, item)
			added = append(added, "atalho "+item.Str("name"))
		}
	}
	features["shortcuts"] = shortcuts
	have, need := childMap(childMap(current, "oauth_config"), "scopes"), base.Map(base.Map(want["oauth_config"])["scopes"])
	union(have, need, "bot", "escopo do bot")
	union(have, need, "user", "escopo do usuário")
	settings := childMap(current, "settings")
	union(childMap(settings, "event_subscriptions"), base.Map(base.Map(want["settings"])["event_subscriptions"]), "bot_events", "evento")
	if settings["socket_mode_enabled"] != true {
		settings["socket_mode_enabled"] = true
		added = append(added, "Socket Mode")
	}
	if v := childMap(settings, "interactivity"); v["is_enabled"] != true {
		v["is_enabled"] = true
		added = append(added, "botões interativos")
	}
	return added, nil
}

func updateApp(ctx context.Context, id string, credential []byte, confirm func([]string) bool) (bool, error) {
	if !slackAppID.MatchString(id) {
		return false, errors.New("app do perfil não identificado")
	}
	r, err := configCall(ctx, credential, "apps.manifest.export", url.Values{"app_id": {id}})
	if err != nil {
		return false, manifestProblem(r, err)
	}
	m := base.Map(r["manifest"])
	if m == nil || base.Map(m["display_information"]) == nil {
		return false, errors.New("manifesto atual indisponível")
	}
	added, err := mergeManifest(m)
	if err != nil || len(added) == 0 || !confirm(added) {
		return false, err
	}
	if r, err = configCall(ctx, credential, "apps.manifest.update", url.Values{"app_id": {id}, "manifest": {base.JSON(m)}}); err != nil {
		return false, manifestProblem(r, err)
	}
	return true, nil
}

// missingScopes compares what Slack reports for the installed credentials.
func missingScopes(ctx context.Context, root string) ([]string, error) {
	m, err := appManifest("")
	if err != nil {
		return nil, err
	}
	need := base.Map(base.Map(m["oauth_config"])["scopes"])
	var out []string
	for _, item := range []struct{ file, key, label string }{{"bot_token", "bot", "bot"}, {"token", "user", "usuário"}} {
		data, err := os.ReadFile(filepath.Join(root, item.file))
		if err != nil {
			return nil, errors.New("credencial ausente: " + item.file)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, slackAPI+"auth.test", nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+string(bytes.TrimSpace(data)))
		clear(data)
		resp, err := slackHTTP.Do(req)
		if err != nil {
			return nil, errors.New("slack:network")
		}
		_, err = decodeSlack(resp)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		have := strings.Split(strings.ReplaceAll(resp.Header.Get("X-OAuth-Scopes"), " ", ""), ",")
		for _, v := range stringList(need[item.key]) {
			if !slices.Contains(have, v) {
				out = append(out, item.label+" "+v)
			}
		}
	}
	return out, nil
}

func openPage(address string) {
	fmt.Fprintln(os.Stderr, address)
	name := map[string]string{"darwin": "open", "linux": "xdg-open"}[runtime.GOOS]
	if name != "" {
		_ = exec.Command(name, address).Run()
	}
}
func manifestLink(m Event) string {
	return slackApps + "?" + url.Values{"new_app": {"1"}, "manifest_json": {base.JSON(m)}}.Encode()
}
func askLine(r *bufio.Reader, label string) (string, error) {
	fmt.Fprint(os.Stderr, label, " > ")
	s, err := r.ReadString('\n')
	if err != nil && (err != io.EOF || s == "") {
		return "", errors.New("leitura interrompida")
	}
	return strings.TrimSpace(s), nil
}
func askConfigToken() ([]byte, error) {
	fmt.Fprintln(os.Stderr, "\nEm Your App Configuration Tokens, gere um token para o seu workspace e copie o Access Token.\nEle vale 12 horas, fica só na memória e não é salvo.")
	openPage(slackApps)
	fmt.Fprint(os.Stderr, "Token de configuração (Enter para criar pelo navegador) > ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return nil, errors.New("leitura interrompida")
	}
	return b, nil
}

func installGuide(id string) {
	page := slackApps
	if slackAppID.MatchString(id) {
		page += "/" + id + "/install-on-team"
	}
	fmt.Fprintln(os.Stderr, "\nFalta instalar. Na página do app, use Install to Workspace e autorize com a sua conta.\nDepois, copie os dois tokens de OAuth & Permissions.")
	openPage(page)
}

// guideApp runs before the credential prompts of a new interactive profile.
func guideApp(ctx context.Context, root string) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) || base.Exists(filepath.Join(root, "bot_token")) {
		return nil
	}
	if data, err := os.ReadFile(filepath.Join(root, "slack-app.json")); err == nil {
		installGuide(base.Parse(string(data)).Str("app_id"))
		return nil
	}
	in := bufio.NewReader(os.Stdin)
	answer, err := askLine(in, "Criar o app do Slack agora? [S/n]")
	if err != nil {
		return err
	}
	if panelIn(strings.ToLower(answer), "n", "nao", "não") {
		return nil
	}
	name, err := askLine(in, "Nome do bot (Enter para Murilinho)")
	if err != nil {
		return err
	}
	if name == "" {
		name = "Murilinho"
	}
	m, err := appManifest(name)
	if err != nil {
		return err
	}
	credential, err := askConfigToken()
	if err != nil {
		return err
	}
	defer clear(credential)
	if len(bytes.TrimSpace(credential)) == 0 {
		fmt.Fprintln(os.Stderr, "Confira o workspace e confirme a criação no navegador. Em Basic Information, gere também um token de app com connections:write.")
		openPage(manifestLink(m))
		return nil
	}
	id, socket, err := createApp(ctx, root, name, credential)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "App criado com os escopos, eventos e botões configurados.")
	if !socket {
		fmt.Fprintln(os.Stderr, "Gere o token de app com connections:write em Basic Information.")
	}
	installGuide(id)
	return nil
}

func appCommand(ctx context.Context, root, action string) error {
	switch action {
	case "status":
		missing, err := missingScopes(ctx, root)
		if err != nil {
			return err
		}
		if len(missing) == 0 {
			fmt.Println("O app tem todos os escopos usados.")
			return nil
		}
		fmt.Println("Faltam:\n- " + strings.Join(missing, "\n- ") + "\nUse app update e reinstale o app.")
		return nil
	case "update", "atualizar":
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return errors.New("execute em um terminal privado")
		}
		data, err := os.ReadFile(filepath.Join(root, "identity.json"))
		if err != nil {
			return errors.New("execute setup neste perfil")
		}
		var id identity
		if json.Unmarshal(data, &id) != nil {
			return errors.New("perfil inválido")
		}
		credential, err := askConfigToken()
		if err != nil {
			return err
		}
		defer clear(credential)
		if len(bytes.TrimSpace(credential)) == 0 {
			return errors.New("a atualização exige o token de configuração")
		}
		changed, err := updateApp(ctx, id.App, credential, func(added []string) bool {
			fmt.Fprintln(os.Stderr, "Vou acrescentar:\n- "+strings.Join(added, "\n- ")+"\nNada será removido.")
			answer, err := askLine(bufio.NewReader(os.Stdin), "Atualizar o app? [s/N]")
			return err == nil && panelIn(strings.ToLower(answer), "s", "sim")
		})
		if err != nil {
			return err
		}
		if !changed {
			fmt.Println("Nenhuma alteração feita.")
			return nil
		}
		installGuide(id.App)
		fmt.Println("App atualizado. Reinstale para valer. Se o Slack emitir tokens novos, substitua os arquivos do perfil. Depois confira com app status.")
		return nil
	}
	return errors.New("use app status ou app update")
}
