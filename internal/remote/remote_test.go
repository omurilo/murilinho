package remote

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCloudflareZones(t *testing.T) {
	for host, ok := range map[string]bool{"demo.trycloudflare.com": true, "demo.z1.trycloudflare.com": true, "demo.z12.trycloudflare.com": true, "demo.z1.trycloudflare.com.example.org": false, "demo.example.com": false} {
		m := tunnelHost.FindStringSubmatch("| https://" + host + " |")
		if (m != nil) != ok || ok && m[1] != host {
			t.Fatal(host)
		}
	}
}

func TestVerifyRemoteLogin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			_, _ = w.Write([]byte(`<form action="/_login"><input name="password"></form>`))
			return
		}
		if r.URL.Path == "/invalid" {
			_, _ = w.Write([]byte("unknown site"))
			return
		}
		http.Error(w, "unavailable", 502)
	}))
	defer server.Close()
	for _, path := range []string{"/login", "/invalid", "/error"} {
		if checkLogin(context.Background(), server.Client(), server.URL+path) != (path == "/login") {
			t.Fatal(path)
		}
	}
}

func TestPanelRemoteGate(t *testing.T) {
	g := &gate{site: testAccess(""), host: "unit.invalid", pass: "fixture", sessions: map[string]time.Time{}} // ggignore
	for i := 0; i < 10; i++ {
		body := "password=wrong" // ggignore
		want := 401
		if i == 0 {
			body = "password=fixture&next=%23job-33" // ggignore
			want = 303
		}
		if i == 9 {
			want = 429
		}
		r := httptest.NewRequest("POST", "https://unit.invalid/_login", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://unit.invalid")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatal(i, w.Code, want)
		}
		if i == 0 {
			c := w.Result().Cookies()[0]
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || w.Header().Get("Location") != "/#job-33" {
				t.Fatal("cookie ou redirecionamento incorreto")
			}
		}
	}
}

func testAccess(root string) Access {
	return Access{
		Root: root, Name: func() string { return "Ana & Bot" },
		Serves:     func(method, path string) bool { return path == "/" || method == "GET" && path == "/api/state" },
		Controller: func() (int, error) { return os.Getpid(), nil },
	}
}

// After the login, only the addresses that the program allows reach the panel,
// and the cookies of the gate stay in the gate.
func TestGateRoutes(t *testing.T) {
	var seen []string
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		if _, err := r.Cookie("murilinho_remote"); err == nil {
			t.Error("the panel received the session of the gate")
		}
	}))
	defer panel.Close()
	g := &gate{site: testAccess(""), host: "unit.invalid", local: panel.URL, sessions: map[string]time.Time{}}
	ask := func(method, path, session string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://unit.invalid"+path, strings.NewReader("{}"))
		r.Header.Set("Origin", "https://unit.invalid")
		r.Header.Set("X-Murilinho-Review", "1")
		if session != "" {
			r.AddCookie(&http.Cookie{Name: "murilinho_remote", Value: session})
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}
	if w := ask("GET", "/", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "Ana &amp; Bot") {
		t.Fatal(w.Code)
	}
	if w := ask("GET", "/api/state", "outra"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	session := g.session(true, "")
	for _, c := range []struct {
		method, path string
		want         int
	}{{"GET", "/", 200}, {"GET", "/api/state", 200}, {"POST", "/api/state", 404}, {"GET", "/api/escuta", 404}, {"DELETE", "/", 405}} {
		if w := ask(c.method, c.path, session); w.Code != c.want {
			t.Error(c, w.Code)
		}
	}
	if strings.Join(seen, ",") != "GET /,GET /api/state" {
		t.Fatal(seen)
	}
}

// The process answers on its socket, gives no password before the address is
// confirmed and takes the tunnel program with it when it stops.
func TestServeAndStop(t *testing.T) {
	// A socket path has to be short.
	root, err := os.MkdirTemp("/tmp", "mr")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	fake := "#!/bin/sh\necho $$ > '" + root + "/tunnel'\nexec sleep 60\n"
	if err = os.WriteFile(filepath.Join(root, "cloudflared"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	a := testAccess(root)
	if err = a.Command(context.Background(), "serve"); err == nil {
		t.Fatal("served without being enabled")
	}
	if err = os.WriteFile(filepath.Join(root, "remote.enabled"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- a.Command(context.Background(), "serve") }()
	var status Event
	var pid int
	for end := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("did not start", status)
		}
		if status, err = Ask(root, Event{"action": "status"}); err == nil {
			raw, _ := os.ReadFile(filepath.Join(root, "tunnel"))
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
	}
	if status["running"] != true || status["ready"] != false || status.Has("url") {
		t.Fatal(status)
	}
	if got, err := Ask(root, Event{"action": "access"}); err != nil || got.Has("password") {
		t.Fatal("password before the address is confirmed", err)
	}
	if got, err := Ask(root, Event{"action": "verify", "candidate": "senha-de-teste"}); err != nil || got["verified"] != false {
		t.Fatal(err)
	}
	if err = a.Command(context.Background(), "stop"); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil || syscall.Kill(pid, 0) == nil || enabled(root) {
		t.Fatal("still open", err)
	}
}

// Only the address of attachments receives a large body, and only after the
// login.
func TestGateUpload(t *testing.T) {
	var got int64
	panel := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got, _ = io.Copy(io.Discard, r.Body) }))
	defer panel.Close()
	site := testAccess("")
	site.Upload, site.UploadSize, site.UploadTime = "/envio", 200000, time.Minute
	site.Serves = func(string, string) bool { return true }
	g := &gate{site: site, host: "unit.invalid", local: panel.URL, sessions: map[string]time.Time{}}
	session := g.session(true, "")
	for _, c := range []struct {
		path, session string
		size, want    int
	}{{"/envio", session, 150000, 200}, {"/envio", "outra", 150000, 401}, {"/envio", session, 200001, 400}, {"/outra", session, 150000, 400}} {
		got = 0
		r := httptest.NewRequest("POST", "https://unit.invalid"+c.path, strings.NewReader(strings.Repeat("a", c.size)))
		r.Header.Set("Origin", "https://unit.invalid")
		r.Header.Set("X-Murilinho-Review", "1")
		r.AddCookie(&http.Cookie{Name: "murilinho_remote", Value: c.session})
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != c.want || c.want == 200 && got != int64(c.size) || c.want != 200 && got != 0 {
			t.Error(c.path, c.size, w.Code, got)
		}
	}
}
