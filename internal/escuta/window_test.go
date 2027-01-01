package escuta

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// spokenFixture is a folder with one finished session.
func spokenFixture(t *testing.T) (string, keyStore, *archive) {
	t.Helper()
	dir, k, a := archiveFixture(t)
	rec := recording{Created: 800000000, Source: "Slack", Closed: true, Phrases: []phrase{{ID: "a", Track: trackApp, Start: 0.2, End: 0.8, Text: "bom dia"}}, Chunks: []chunk{{trackApp, 0, sampleRate}}}
	if err := a.store(make([]int16, sampleRate), 0); err != nil {
		t.Fatal(err)
	}
	if err := a.save(rec); err != nil {
		t.Fatal(err)
	}
	return dir, k, a
}

func TestRestore(t *testing.T) {
	dir, k, a := spokenFixture(t)
	key, _ := k.get("archive-v1", false)
	var pack bytes.Buffer
	if _, _, err := a.snapshot(&pack); err != nil {
		t.Fatal(err)
	}
	good := pack.Bytes()
	if _, err := restoreArchive(bytes.NewReader(good), dir, key); err == nil || !strings.Contains(err.Error(), "já existe") {
		t.Fatal(err)
	}
	other := t.TempDir()
	bad := bytes.Clone(good)
	bad[len(bad)-1] ^= 1
	for name, data := range map[string][]byte{"vazia": nil, "cortada": good[:len(good)-5], "sobrando": append(bytes.Clone(good), 1), "alterada": bad, "outro formato": append([]byte("MES2"), good[4:]...)} {
		if _, err := restoreArchive(bytes.NewReader(data), other, key); err == nil {
			t.Fatal(name)
		}
	}
	stranger, _ := fileKeys(t.TempDir()).get("archive-v1", true)
	if _, err := restoreArchive(bytes.NewReader(good), other, stranger); err == nil || !strings.Contains(err.Error(), "outra chave") {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(other); len(left) != 0 {
		t.Fatal("left pieces", left)
	}
	id, err := restoreArchive(bytes.NewReader(good), other, key)
	if err != nil || id != a.id {
		t.Fatal(id, err)
	}
	back, err := openArchive(other, id, key)
	if err != nil {
		t.Fatal(err)
	}
	var again bytes.Buffer
	if r, _, err := back.snapshot(&again); err != nil || r.transcript() != "[00:00:00] Reunião — bom dia" || !bytes.Equal(again.Bytes(), good) {
		t.Fatal(err)
	}
}

// fakeDrive is a folder that answers as rclone would.
func fakeDrive(t *testing.T, folder string) (drive, string) {
	t.Helper()
	cloud := t.TempDir()
	d := newDrive(folder)
	d.run = func(_ context.Context, args ...string) (string, error) {
		if args[0] != "--config" || !strings.HasPrefix(args[1], folder) {
			t.Error("wrong account", args)
		}
		config := args[1]
		args = args[2:]
		copyFile := func(from, to string) (string, error) {
			b, err := os.ReadFile(from)
			if err == nil {
				err = os.WriteFile(to, b, 0600)
			}
			return "", err
		}
		switch args[0] {
		case "config":
			if !slices.Contains(args, "drive.file") {
				t.Error("asked for more than its own files")
			}
			return "", os.WriteFile(config, []byte("x"), 0644)
		case "lsf":
			entries, _ := os.ReadDir(cloud)
			out := "foto.jpg\nEscuta-1-x.mespack\n"
			for _, e := range entries {
				out += e.Name() + "\n"
			}
			return out, nil
		case "copyto":
			if name, ok := strings.CutPrefix(args[2], driveRemote); ok {
				return copyFile(args[1], filepath.Join(cloud, name))
			}
			return copyFile(filepath.Join(cloud, strings.TrimPrefix(args[1], driveRemote)), args[2])
		}
		return "", errors.New("comando inesperado")
	}
	return d, cloud
}

func TestDrive(t *testing.T) {
	dir, k, a := spokenFixture(t)
	key, _ := k.get("archive-v1", false)
	d, cloud := fakeDrive(t, dir)
	ctx := context.Background()
	if err := d.save(ctx, a); err == nil {
		t.Fatal("not connected")
	}
	if err := d.connect(ctx); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(d.config()); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if err := d.save(ctx, a); err != nil {
		t.Fatal(err)
	}
	names, err := d.list(ctx)
	if err != nil || len(names) != 1 || time.Since(driveWhen(names[0])) > time.Minute {
		t.Fatal(names, err)
	}
	if b, _ := os.ReadFile(filepath.Join(cloud, names[0])); bytes.Contains(b, []byte("bom dia")) {
		t.Fatal("readable copy")
	}
	if err := os.RemoveAll(a.dir); err != nil {
		t.Fatal(err)
	}
	if id, err := d.restore(ctx, names[0], key); err != nil || id != a.id {
		t.Fatal(id, err)
	}
	if _, err := d.restore(ctx, "../x", key); err == nil {
		t.Fatal("bad name")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			t.Fatal("left behind", e.Name())
		}
	}
	// A failed change of account keeps the one that worked.
	d.run = func(context.Context, ...string) (string, error) { return "", errors.New("sem rede") }
	if d.connect(ctx) == nil || !d.connected() {
		t.Fatal("lost the account")
	}
}

type windowCase struct {
	*testing.T
	w      *window
	srv    *httptest.Server
	cookie *http.Cookie
	quit   chan struct{}
}

func windowFixture(t *testing.T) *windowCase {
	t.Helper()
	dir, k, _ := spokenFixture(t)
	c := &windowCase{T: t, quit: make(chan struct{}, 1)}
	c.srv = httptest.NewUnstartedServer(nil)
	var port int
	_, _ = fmt.Sscanf(c.srv.Listener.Addr().String(), "127.0.0.1:%d", &port)
	c.w = newWindow(desk{folder: dir, keys: k, out: io.Discard}, port, func() { c.quit <- struct{}{} })
	c.w.apps = func(context.Context) ([]string, error) { return []string{"Slack"}, nil }
	c.srv.Config.Handler = c.w
	c.srv.Start()
	t.Cleanup(c.srv.Close)
	return c
}

func (c *windowCase) send(method, path string, body any, change func(*http.Request)) (int, string) {
	c.Helper()
	var in io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		in = bytes.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		in = bytes.NewReader(raw)
	}
	r, _ := http.NewRequest(method, c.srv.URL+path, in)
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	if method == "POST" {
		r.Header.Set("Origin", c.srv.URL)
		r.Header.Set("X-Murilinho-Escuta", "1")
	}
	if change != nil {
		change(r)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		c.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	for _, one := range res.Cookies() {
		c.cookie = one
	}
	return res.StatusCode, string(b)
}
func (c *windowCase) does(method, path string, body any) object {
	c.Helper()
	code, out := c.send(method, path, body, nil)
	if code != 200 {
		c.Fatal(method, path, code, out)
	}
	return parsed(out)
}

func parsed(text string) (o object) {
	_ = json.Unmarshal([]byte(text), &o)
	return o
}

func items(v any) (out []object) {
	list, _ := v.([]any)
	for _, one := range list {
		if o, ok := one.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

// Nobody gets in without the code of the command, and the code works once.
func TestWindowDoor(t *testing.T) {
	c := windowFixture(t)
	for _, path := range []string{"/", "/api/state", "/api/key", "/?codigo=errado"} {
		if code, out := c.send("GET", path, nil, nil); code != 403 || strings.Contains(out, "Slack") {
			t.Fatal(path, code, out)
		}
	}
	link := strings.TrimPrefix(c.w.address(), c.srv.URL)
	late := strings.TrimPrefix(c.w.address(), c.srv.URL)
	c.w.mu.Lock()
	c.w.codes[strings.TrimPrefix(late, "/?codigo=")] = time.Now().Add(-time.Second)
	c.w.mu.Unlock()
	if code, _ := c.send("GET", late, nil, nil); code != 403 {
		t.Fatal("expired code")
	}
	if code, _ := c.send("GET", link, nil, nil); code != 200 || c.cookie == nil || !c.cookie.HttpOnly || c.cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal(code, c.cookie)
	}
	good := c.cookie
	if code, _ := c.send("GET", link, nil, nil); code != 403 {
		t.Fatal("code used twice")
	}
	if code, out := c.send("GET", "/", nil, nil); code != 200 || !strings.Contains(out, "Nova escuta") {
		t.Fatal(code)
	}
	// Another site, another name for this computer, or a form cannot act.
	for name, change := range map[string]func(*http.Request){
		"origem":    func(r *http.Request) { r.Header.Set("Origin", "https://exemplo.com") },
		"cabeçalho": func(r *http.Request) { r.Header.Del("X-Murilinho-Escuta") },
		"nome":      func(r *http.Request) { r.Host = "exemplo.com" },
		"cookie":    func(r *http.Request) { r.Header.Set("Cookie", "murilinho_escuta=x") },
	} {
		if code, _ := c.send("POST", "/api/start", object{"app": "Slack", "consent": true}, change); code != 403 {
			t.Fatal(name, code)
		}
	}
	if c.cookie = good; c.does("GET", "/api/state", nil).str("phase") != "idle" {
		t.Fatal("state")
	}
}

func TestWindowRecording(t *testing.T) {
	prev := openFeed
	defer func() { openFeed = prev }()
	openFeed = func(context.Context, ...string) (*feed, error) {
		pcm := make([]int16, sampleRate*60)
		for i := range pcm {
			pcm[i] = 100
		}
		return &feed{pcm: pcm}, nil
	}
	c := windowFixture(t)
	c.send("GET", strings.TrimPrefix(c.w.address(), c.srv.URL), nil, nil)
	c.w.begin = func(_ context.Context, app, _, _ string, mic bool) (*capture, error) {
		key, _ := c.w.desk.keys.get("archive-v1", false)
		a, err := createArchive(c.w.desk.folder, key)
		if err != nil {
			return nil, err
		}
		x := &capture{archive: a, asr: fakeASR(t), app: app, mic: mic, streams: func(context.Context) ([]soundStream, error) { return []soundStream{{1, app, "", 0}}, nil },
			news: func(context.Context) <-chan struct{} { return nil }, alive: func(int) bool { return true }, rec: recording{Created: 900000000, Source: app}}
		return x, a.save(x.rec)
	}
	if code, out := c.send("POST", "/api/start", object{"app": "Slack"}, nil); code != 409 || !strings.Contains(out, "concordam") {
		t.Fatal(code, out)
	}
	until := func(phase string) object {
		t.Helper()
		for range 200 {
			if s := c.does("GET", "/api/state", nil); s.str("phase") == phase {
				return s
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("never", phase)
		return nil
	}
	c.does("POST", "/api/start", object{"app": "Slack", "lang": "pt", "consent": true})
	if s := until("recording"); s["lines"] == nil || s["sessions"] == nil {
		t.Fatal("the page needs lists, even empty", s)
	}
	if code, _ := c.send("POST", "/api/start", object{"app": "Slack", "consent": true}, nil); code != 409 {
		t.Fatal("two recordings")
	}
	if code, _ := c.send("POST", "/api/close", object{}, nil); code != 409 {
		t.Fatal("closed while recording")
	}
	time.Sleep(600 * time.Millisecond)
	c.does("POST", "/api/pause", object{})
	if s := until("paused"); len(s["lines"].([]any)) != 1 {
		t.Fatal(s)
	}
	c.does("POST", "/api/finish", object{})
	s := until("idle")
	if len(items(s["sessions"])) != 2 || s.str("last") != items(s["sessions"])[0].str("id") {
		t.Fatal(s)
	}
	if code, _ := c.send("POST", "/api/pause", object{}, nil); code != 409 {
		t.Fatal("nothing to pause")
	}
}

func TestWindowSessions(t *testing.T) {
	c := windowFixture(t)
	c.send("GET", strings.TrimPrefix(c.w.address(), c.srv.URL), nil, nil)
	id := items(c.does("GET", "/api/state", nil)["sessions"])[0].str("id")
	if s := c.does("GET", "/api/session/"+id, nil); len(items(s["phrases"])) != 1 || s["revised"] != false {
		t.Fatal(s)
	}
	if code, out := c.send("GET", "/api/audio/"+id+"/0", nil, nil); code != 200 || !strings.HasPrefix(out, "RIFF") {
		t.Fatal(code)
	}
	for _, path := range []string{"/api/audio/" + id + "/1", "/api/audio/" + id + "/-1", "/api/nada"} {
		if code, _ := c.send("GET", path, nil, nil); code != 404 {
			t.Fatal(path, code)
		}
	}
	c.does("POST", "/api/session/"+id+"/save", object{"text": "Bom dia, Ana."})
	if s := c.does("GET", "/api/session/"+id, nil); s.str("text") != "Bom dia, Ana." || !strings.Contains(s.str("original"), "bom dia") {
		t.Fatal(s)
	}
	if out := c.does("POST", "/api/session/"+id+"/export", object{"request": "crie os cards"}).str("text"); !strings.HasPrefix(out, "Selo Ed25519") || !strings.Contains(out, "Revisão humana") || !strings.Contains(out, "crie os cards") {
		t.Fatal(out)
	}
	_, pack := c.send("GET", "/api/pack/"+id, nil, nil)
	if code, _ := c.send("POST", "/api/session/"+id+"/delete", object{}, nil); code != 409 {
		t.Fatal("deleted without confirming")
	}
	c.does("POST", "/api/session/"+id+"/delete", object{"confirm": true})
	if len(items(c.does("GET", "/api/state", nil)["sessions"])) != 0 {
		t.Fatal("still there")
	}
	if code, out := c.send("POST", "/api/restore", []byte(pack), nil); code != 200 || parsed(out).str("id") != id {
		t.Fatal(code, out)
	}
	for _, bad := range []string{"..%2F..", "chaves", ""} {
		if code, _ := c.send("GET", "/api/session/"+bad, nil, nil); code == 200 {
			t.Fatal(bad)
		}
	}
	c.does("POST", "/api/close", object{})
	select {
	case <-c.quit:
	case <-time.After(2 * time.Second):
		t.Fatal("did not close")
	}
}

func TestShortcut(t *testing.T) {
	dir := t.TempDir()
	if err := placeShortcut(dir, `/home/ana/meu $app/100%/murilinho`); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "applications", "murilinho-escuta.desktop"))
	if err != nil || !strings.Contains(string(b), `Exec="/home/ana/meu \\$app/100%%/murilinho" escuta open`+"\n") || !strings.Contains(string(b), "Terminal=false") {
		t.Fatal(string(b), err)
	}
	if placeShortcut(dir, "/a\nExec=x") == nil {
		t.Fatal("line break")
	}
}

// Only who installed the transcriber gets the new one, and only when it changed.
func TestListenerOld(t *testing.T) {
	dir := t.TempDir()
	if listenerOld(dir) {
		t.Fatal("nothing installed")
	}
	if err := os.Mkdir(filepath.Join(dir, "motor"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, "motor", name), []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("escuta-asr", "x")
	if !listenerOld(dir) {
		t.Fatal("version 1.3.0 wrote no number")
	}
	write("versao", listenerVersion+"\n")
	if listenerOld(dir) {
		t.Fatal("up to date")
	}
	write("versao", "0")
	if !listenerOld(dir) {
		t.Fatal("old")
	}
}

// The app receives the address by its input, comes to the front when asked, and
// a failure says what is missing.
func TestWindowNative(t *testing.T) {
	c := windowFixture(t)
	dir := t.TempDir()
	program := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	log := filepath.Join(dir, "log")
	good := program("boa", `while read -r l; do echo "$l" >> "`+log+`"; done`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	if c.w.raise() {
		t.Fatal("nothing to raise")
	}
	go func() { done <- c.w.native(ctx, good) }()
	for i := 0; !c.w.raise(); i++ {
		if i > 200 {
			t.Fatal("never opened")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	if lines := strings.Split(string(b), "\n"); !strings.HasPrefix(lines[0], c.srv.URL+"/?codigo=") || lines[1] != "mostrar" {
		t.Fatal(string(b))
	}
	for path, want := range map[string]string{program("sem-biblioteca", "exit 127"): "libwebkit2gtk", program("sem-tela", "exit 3"): "tela", filepath.Join(dir, "nada"): "escuta install"} {
		if err := c.w.native(context.Background(), path); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatal(path, err)
		}
	}
}
