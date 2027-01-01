package slack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"murilinho/internal/base"
)

func fakeSlackAPI(t *testing.T, fn func(method string, r *http.Request) (Event, string)) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, scopes := fn(strings.TrimPrefix(r.URL.Path, "/"), r)
		w.Header().Set("X-OAuth-Scopes", scopes)
		_ = json.NewEncoder(w).Encode(body)
	}))
	old := API
	API = srv.URL + "/"
	t.Cleanup(func() { API = old; srv.Close() })
}

func TestManifestCoversCode(t *testing.T) {
	m, err := appManifest("Meu Bot")
	if err != nil || base.Map(m["display_information"]).Str("name") != "Meu Bot" {
		t.Fatal(err)
	}
	if _, err = appManifest(strings.Repeat("x", 36)); err == nil {
		t.Fatal("name too long")
	}
	features := base.Map(m["features"])
	if features.Has("assistant_view") || base.Map(features["agent_view"]).Str("agent_description") == "" {
		t.Fatal("new apps require agent_view")
	}
	scopes := base.Map(base.Map(m["oauth_config"])["scopes"])
	for _, v := range []string{"channels:read", "groups:read", "users:read", "reactions:write", "chat:write"} {
		if !slices.Contains(base.Strings(scopes["bot"]), v) {
			t.Error("missing", v)
		}
	}
	// The owner's credential only reads, apart from messages sent through message.go.
	for _, v := range base.Strings(scopes["user"]) {
		if strings.Contains(v, "write") && !base.In(v, "chat:write", "im:write") {
			t.Error("write scope for the owner's credential", v)
		}
	}
	u, err := url.Parse(manifestLink(m))
	if err != nil || u.Host != "api.slack.com" || u.Query().Get("new_app") != "1" || base.Parse(u.Query().Get("manifest_json")) == nil {
		t.Fatal(u, err)
	}
}

func TestCreateApp(t *testing.T) {
	const credential = "xoxe.xoxp-config" // ggignore
	calls := 0
	reply := Event{"ok": true, "app_id": "A0NOVO1234", "app_token": "xapp-emitido", "credentials": Event{"client_secret": "nao-guardar"}} // ggignore
	fakeSlackAPI(t, func(method string, r *http.Request) (Event, string) {
		calls++
		if method != "apps.manifest.create" || r.Header.Get("Authorization") != "Bearer "+credential || r.FormValue("generate_app_token") != "true" || r.URL.RawQuery != "" {
			t.Error(method, r.URL)
		}
		if base.Map(base.Parse(r.FormValue("manifest"))["settings"])["socket_mode_enabled"] != true {
			t.Error("Socket Mode")
		}
		return reply, ""
	})
	root := t.TempDir()
	id, socket, err := createApp(context.Background(), root, "Bot", []byte(credential+"\n"))
	if err != nil || id != "A0NOVO1234" || !socket {
		t.Fatal(id, socket, err)
	}
	files, _ := os.ReadDir(root)
	for _, f := range files {
		info, _ := f.Info()
		data, _ := os.ReadFile(filepath.Join(root, f.Name()))
		if info.Mode().Perm() != 0600 || strings.Contains(string(data), credential) || strings.Contains(string(data), "nao-guardar") {
			t.Fatal("exposed credential", f.Name())
		}
	}
	if _, _, err = createApp(context.Background(), root, "Bot", []byte(credential)); err == nil || calls != 1 {
		t.Fatal("created a second app")
	}
	reply = Event{"ok": true, "app_id": "A0NOVO1234"}
	if _, socket, err = createApp(context.Background(), t.TempDir(), "Bot", []byte(credential)); err != nil || socket {
		t.Fatal("Slack may omit the app credential", err)
	}
	reply = Event{"ok": false, "error": "invalid_manifest", "errors": []Event{{"pointer": "/features", "message": "inválido"}}}
	root = t.TempDir()
	if _, _, err = createApp(context.Background(), root, "Bot", []byte(credential)); err == nil || !strings.Contains(err.Error(), "/features") || strings.Contains(err.Error(), credential) || base.Exists(filepath.Join(root, "slack-app.json")) {
		t.Fatal(err)
	}
}

func TestUpdateAppOnlyAdds(t *testing.T) {
	current := func() Event {
		return Event{
			"display_information": Event{"name": "Existente"},
			"features":            Event{"assistant_view": Event{"assistant_description": "antiga"}, "shortcuts": []Event{{"name": "x"}}},
			"oauth_config":        Event{"redirect_urls": []string{"https://exemplo.test"}, "scopes": Event{"bot": []string{"files:write", "chat:write"}, "user": []string{"usergroups:read"}}},
			"settings":            Event{"event_subscriptions": Event{"bot_events": []string{"reaction_added"}}, "org_deploy_enabled": true},
		}
	}
	var sent Event
	fakeSlackAPI(t, func(method string, r *http.Request) (Event, string) {
		if r.FormValue("app_id") != "A0ATUAL123" {
			t.Error("app")
		}
		if method == "apps.manifest.export" {
			return Event{"ok": true, "manifest": current()}, ""
		}
		sent = base.Parse(r.FormValue("manifest"))
		return Event{"ok": true, "app_id": "A0ATUAL123"}, ""
	})
	ctx := context.Background()
	if ok, err := updateApp(ctx, "A0ATUAL123", []byte("x"), func([]string) bool { return false }); ok || err != nil || sent != nil {
		t.Fatal("updated without confirmation")
	}
	var added []string
	if ok, err := updateApp(ctx, "A0ATUAL123", []byte("x"), func(v []string) bool { added = v; return true }); !ok || err != nil {
		t.Fatal(err)
	}
	if slices.Contains(added, "escopo do bot chat:write") || !slices.Contains(added, "escopo do bot groups:read") || !slices.Contains(added, "evento message.groups") {
		t.Fatal(added)
	}
	features, oauth := base.Map(sent["features"]), base.Map(sent["oauth_config"])
	scopes := base.Map(oauth["scopes"])
	if base.Map(features["assistant_view"]).Str("assistant_description") != "antiga" || features.Has("agent_view") || !features.Has("shortcuts") || len(base.Strings(oauth["redirect_urls"])) != 1 || base.Map(sent["settings"])["org_deploy_enabled"] != true || base.Map(sent["display_information"]).Str("name") != "Existente" {
		t.Fatal("lost configuration", sent)
	}
	if !slices.Contains(base.Strings(scopes["bot"]), "files:write") || !slices.Contains(base.Strings(scopes["user"]), "usergroups:read") {
		t.Fatal("removed scope")
	}
	if again, err := mergeManifest(sent); err != nil || len(again) != 0 {
		t.Fatal(again, err)
	}
	if _, err := updateApp(ctx, "", []byte("x"), nil); err == nil {
		t.Fatal("missing app")
	}
}

func TestMissingScopes(t *testing.T) {
	root := t.TempDir()
	for name, v := range map[string]string{"bot_token": "bot", "token": "user"} {
		if err := SaveCredential(root, name, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	m, _ := appManifest("")
	need := base.Map(base.Map(m["oauth_config"])["scopes"])
	fakeSlackAPI(t, func(_ string, r *http.Request) (Event, string) {
		if r.Header.Get("Authorization") == "Bearer bot" {
			return Event{"ok": true}, strings.Join(base.Strings(need["bot"])[1:], ", ")
		}
		return Event{"ok": true}, strings.Join(base.Strings(need["user"]), ",")
	})
	if got, err := missingScopes(context.Background(), root); err != nil || !slices.Equal(got, []string{"bot app_mentions:read"}) {
		t.Fatal(got, err)
	}
}
