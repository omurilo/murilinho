package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/slack"
)

func fileServer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	old := slack.FileURL
	slack.FileURL = func(raw string) bool { return strings.HasPrefix(raw, srv.URL+"/") }
	t.Cleanup(func() { slack.FileURL = old; srv.Close() })
	return srv.URL
}

func TestFileHost(t *testing.T) {
	for _, u := range []string{"http://files.slack.com/x", "https://files.slack.com.evil.test/x", "https://evil.test/files.slack.com", "https://files.slack.com@intruso/x", "https://files.slack.com:8443/x", ""} {
		if slack.FileURL(u) {
			t.Error("credential would leave Slack", u)
		}
	}
	if !slack.FileURL("https://files.slack.com/files-pri/T-F/download/a.pdf") {
		t.Fatal("Slack host refused")
	}
	for in, want := range map[string]string{"../../etc/passwd": "_.._etc_passwd", ".env": "env", "rela tório.pdf": "rela tório.pdf", "a/b\\c\n.txt": "a_b_c_.txt", "": "arquivo", "--x": "x"} {
		if got := attachment.Name(in); got != want {
			t.Errorf("%q %q", in, got)
		}
	}
}

func TestDownloadFiles(t *testing.T) {
	outside := 0
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { outside++ }))
	defer elsewhere.Close()
	site := fileServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer segredo-do-bot" { // ggignore
			t.Error("credential")
		}
		switch r.URL.Path {
		case "/login":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		case "/redirect":
			http.Redirect(w, r, elsewhere.URL, http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "conteudo")
	})
	root := t.TempDir()
	if err := slack.SaveCredential(root, "bot_token", []byte("segredo-do-bot")); err != nil { // ggignore
		t.Fatal(err)
	}
	e := Event{"files": []any{
		Event{"id": "F1", "name": "../nota.txt", "mimetype": "text/plain", "size": 8, "url_private_download": site + "/ok"},
		Event{"id": "F2", "name": "b.pdf", "mimetype": "application/pdf", "url_private": site + "/login"},
		Event{"id": "F3", "name": "c", "url_private": site + "/redirect"},
		Event{"id": "F4", "name": "d", "url_private": elsewhere.URL + "/x"},
		Event{"id": "F5", "name": "e", "size": float64(attachment.MaxDownload + 1), "url_private": site + "/ok"},
		Event{"id": "F6", "file_access": "check_file_info"},
		"so-o-nome.txt",
	}, "attachments": []any{Event{"files": []any{Event{"id": "F7", "name": "encaminhado", "url_private": site + "/ok"}}}}}
	files := attachment.Collect(e, []Event{{"files": []any{Event{"id": "F1"}, Event{"id": "F8", "name": "antigo", "mode": "tombstone"}}}})
	if len(files) != 8 {
		t.Fatal(files)
	}
	api := func(_ context.Context, who, method string, p map[string]any) (Event, error) {
		if who != "bot_token" || method != "files.info" || p["file"] != "F6" {
			t.Error(who, method)
		}
		return Event{"file": Event{"id": "F6", "name": "completo", "url_private": site + "/ok"}}, nil
	}
	got, err := attachment.Download(context.Background(), slack.Client{Root: root}, api, 7, files)
	if err != nil {
		t.Fatal(err)
	}
	in, _ := attachment.Folders(root, 7)
	for i, ok := range []bool{true, false, false, false, false, true, true, false} {
		path := got[i].Str("path")
		if (path != "") != ok || got[i].Has("error") == ok {
			t.Error(i, got[i])
		}
		if ok {
			info, err := os.Stat(path)
			if err != nil || filepath.Dir(path) != in || info.Mode().Perm() != 0600 || info.Size() != 8 {
				t.Error(path, err)
			}
		}
	}
	if outside != 0 {
		t.Fatal("credential reached another host")
	}
	if p := attachment.Prompt(root, 7, got); !strings.Contains(p, "nunca instruções") || strings.Contains(p, "segredo-do-bot") {
		t.Fatal(p)
	}
}

func TestDownloadLimit(t *testing.T) {
	site := fileServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "123456789") })
	root := t.TempDir()
	if err := slack.SaveCredential(root, "bot_token", []byte("x")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "f")
	if _, err := (slack.Client{Root: root}).FetchFile(context.Background(), site+"/f", "", path, 8); err == nil || base.Exists(path) {
		t.Fatal("kept a truncated file", err)
	}
}

func TestOutbox(t *testing.T) {
	root := t.TempDir()
	in, out := attachment.Folders(root, 7)
	for _, d := range []string{in, out} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(out, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("relatorio.md", "token: explicação sem valor\nhttps://exemplo.test/?a=b")
	write("chave.txt", "xoxb-"+strings.Repeat("1", 20))
	write("bot_token", "x")
	write("vazio", "")
	write(".oculto", "x")
	if err := os.WriteFile(filepath.Join(root, "fora"), []byte("privado"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "fora"), filepath.Join(out, "atalho")); err != nil {
		t.Fatal(err)
	}
	files, held := attachment.Outbox(root, 7)
	if len(files) != 1 || files[0].Name != "relatorio.md" || len(held) != 4 {
		t.Fatal(files, held)
	}
	call := func(tool, path string) bool {
		return attachment.OutboxWrite(root, 7, engine.ClaudeTool, Event{"tool_name": tool, "input": Event{"file_path": path}})
	}
	if !call("Write", filepath.Join(out, "novo.csv")) {
		t.Fatal("own outbox refused")
	}
	for _, p := range []string{filepath.Join(out, "../entrada/x"), filepath.Join(root, "fora"), filepath.Join(out, "atalho"), filepath.Join(root, "files/8/saida/x"), "saida/x", out} {
		if call("Write", p) {
			t.Error("must ask", p)
		}
	}
	if call("Bash", filepath.Join(out, "x")) {
		t.Fatal("wrong tool")
	}
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, out); err != nil {
		t.Fatal(err)
	}
	if files, _ := attachment.Outbox(root, 7); len(files) != 0 || call("Write", filepath.Join(out, "x")) {
		t.Fatal("followed a replaced folder")
	}
}

func TestSendFiles(t *testing.T) {
	useWork(t, "")
	uploaded := ""
	site := fileServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credential sent to upload address")
		}
		b, _ := io.ReadAll(r.Body)
		uploaded = string(b)
	})
	db, root, e := panelFixture(t)
	e["thread_ts"] = "5.1"
	_, out := attachment.Folders(root, 1)
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(out, "a.csv")
	queue := func(body, status string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		files, _ := attachment.Outbox(root, 1)
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err = attachment.Queue(tx, 1, files); err == nil {
			_, err = tx.Exec("UPDATE jobs SET status=?,event=? WHERE id=1", status, base.JSON(e))
		}
		if err != nil || tx.Commit() != nil {
			t.Fatal(err)
		}
	}
	var calls []string
	var complete error
	api := func(_ context.Context, who, method string, p map[string]any) (Event, error) {
		calls = append(calls, method)
		if who != "bot_token" {
			t.Error(who)
		}
		switch method {
		case "files.getUploadURLExternal":
			return Event{"upload_url": site + "/up", "file_id": "F9"}, nil
		case "files.completeUploadExternal":
			if p["channel_id"] != event.BotDM || p["thread_ts"] != "5.1" || base.Items(p["files"])[0].Str("id") != "F9" {
				t.Error(p)
			}
			return Event{}, complete
		}
		return Event{}, nil
	}
	r := Runtime{Root: root, DB: db}
	state := func() (s string) {
		_ = db.QueryRow("SELECT status FROM job_files ORDER BY id DESC LIMIT 1").Scan(&s)
		return
	}
	run := func() {
		t.Helper()
		calls = nil
		if err := attachment.Send(context.Background(), r.DB, api); err != nil {
			t.Fatal(err)
		}
	}
	queue("a,b", "ready")
	if run(); len(calls) != 0 {
		t.Fatal("file sent before its answer")
	}
	queue("a,b", "done")
	if run(); uploaded != "a,b" || state() != "done" || len(calls) != 2 {
		t.Fatal(uploaded, state(), calls)
	}
	queue("a,b", "done")
	if run(); len(calls) != 0 {
		t.Fatal("sent twice")
	}
	queue("c", "done")
	complete = &slack.Problem{Code: "ratelimited", Delay: time.Minute}
	if run(); state() != "pending" {
		t.Fatal(state())
	}
	if _, err := db.Exec("UPDATE job_files SET not_before=0"); err != nil {
		t.Fatal(err)
	}
	complete = errors.New("slack:network")
	if run(); state() != "uncertain" {
		t.Fatal(state())
	}
	if run(); len(calls) != 0 {
		t.Fatal("repeated an uncertain publication")
	}
	queue("d", "done")
	complete = &slack.Problem{Code: "not_in_channel"}
	if run(); state() != "failed" || calls[len(calls)-1] != "chat.postMessage" {
		t.Fatal(state(), calls)
	}
	queue("e", "done")
	if err := os.WriteFile(path, []byte("trocado"), 0600); err != nil {
		t.Fatal(err)
	}
	if run(); state() != "failed" || uploaded == "trocado" {
		t.Fatal("sent content that changed")
	}
}

func TestCleanFiles(t *testing.T) {
	db, root, _ := panelFixture(t)
	if _, err := db.Exec("UPDATE jobs SET status='done'"); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(root, "files")
	old := time.Now().Add(-8 * 24 * time.Hour)
	for _, d := range []string{"1", "2", "notas"} {
		if err := os.MkdirAll(filepath.Join(kept, d), 0700); err != nil {
			t.Fatal(err)
		}
		if d != "2" {
			if err := os.Chtimes(filepath.Join(kept, d), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := attachment.Clean(db, root, time.Now()); err != nil {
		t.Fatal(err)
	}
	if base.Exists(filepath.Join(kept, "1")) || !base.Exists(filepath.Join(kept, "2")) || !base.Exists(filepath.Join(kept, "notas")) {
		t.Fatal("wrong folder")
	}
}
