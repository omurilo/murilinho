package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

const remoteLogin = `<!doctype html><html lang="pt-BR"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Entrar · %s</title><style>body{background:#100c0e;color:#f4edef;font:16px system-ui;display:grid;place-items:center;min-height:95dvh}main{max-width:380px;padding:32px;background:#1a1416;border-radius:16px}label{display:block;margin-bottom:10px}input,button{font:inherit;padding:12px;width:100%%;box-sizing:border-box;border-radius:10px;border:1px solid #ffffff29;background:#221a1d;color:#fff}button{background:#f33690;color:#100c0e;margin:14px auto;font-weight:700}</style><main><h1>%s</h1><p>Entre com a senha desta execução para acessar o painel.</p><p role="alert">%s</p><form method="post" action="/_login"><input type="hidden" name="next"><label for="password">Senha de acesso</label><input type="password" id="password" name="password" autocomplete="current-password" required maxlength="200" autofocus><button>Entrar no painel</button></form><script nonce="%s">const next=/^#job-[1-9][0-9]*$/.test(location.hash)?location.hash:''; document.querySelector('[name=next]').value=next;document.querySelector('form').action='/_login'+next;</script><p>A sessão dura até 12 horas. Reiniciar o acesso remoto gera uma nova senha.</p></main></html>`

var remoteRoute = regexp.MustCompile("^#job-[1-9][0-9]*$")
var tunnelHost = regexp.MustCompile(`https://([a-z0-9-]+(?:\.z[0-9]+)?\.trycloudflare\.com)(?:[\s|/]|$)`)

type remoteGate struct {
	confirmedUntil          time.Time
	mu                      sync.Mutex
	host, pass, local       string
	sessions                map[string]time.Time
	failures, verifications []time.Time
}

func (g *remoteGate) verify(pass string, approval bool) (bool, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	failures := &g.failures
	if approval {
		failures = &g.verifications
	}
	now := time.Now()
	for len(*failures) > 0 && now.Sub((*failures)[0]) > time.Minute {
		*failures = (*failures)[1:]
	}
	if len(*failures) >= 8 {
		return false, true
	}
	if len(pass) > 200 || !base.Equal(pass, g.pass) {
		*failures = append(*failures, now)
		return false, false
	}
	return true, false
}
func (g *remoteGate) getHost() string { g.mu.Lock(); defer g.mu.Unlock(); return g.host }
func (g *remoteGate) session(create bool, token string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	earliest := now.Add(24 * time.Hour)
	oldest := ""
	for k, t := range g.sessions {
		if !now.Before(t) {
			delete(g.sessions, k)
		} else if t.Before(earliest) {
			oldest = k
			earliest = t
		}
	}
	if create {
		if len(g.sessions) >= 64 {
			delete(g.sessions, oldest)
		}
		token = base.Random()
		g.sessions[token] = now.Add(12 * time.Hour)
	}
	if _, ok := g.sessions[token]; ok {
		return token
	}
	return ""
}
func (g *remoteGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	nonce := base.Random()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	reject := func(code int) { base.Reply(w, code, Event{"error": "Acesso inválido."}) }
	login := func(code int, msg string) {
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		name := html.EscapeString(agentName)
		_, _ = fmt.Fprintf(w, remoteLogin, name, name, msg, nonce)
	}
	host := g.getHost()
	origin := r.Header.Get("Origin")
	path := r.URL.RequestURI()
	if host == "" || r.Host != host || len(r.Header.Values("Origin")) > 1 || origin != "" && origin != "https://"+host {
		reject(403)
		return
	}
	if r.Method == "POST" {
		if origin != "https://"+host || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			reject(403)
			return
		}
		if r.ContentLength < 1 || r.ContentLength > 16000 || len(r.TransferEncoding) > 0 {
			reject(400)
			return
		}
		if path == "/_login" {
			if strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/x-www-form-urlencoded" || r.ContentLength > 2048 || r.ParseForm() != nil || len(r.PostForm) > 2 || len(r.PostForm["password"]) != 1 {
				reject(400)
				return
			}
			if ok, limited := g.verify(r.PostForm.Get("password"), false); limited {
				login(429, "Muitas tentativas. Aguarde um minuto.")
				return
			} else if !ok {
				login(401, "Senha incorreta.")
				return
			}
			dest := "/"
			if next := r.PostForm.Get("next"); remoteRoute.MatchString(next) {
				dest += next
			}
			http.SetCookie(w, &http.Cookie{Name: "murilinho_remote", Value: g.session(true, ""), Path: "/", MaxAge: 43200, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
			h.Set("Location", dest)
			w.WriteHeader(303)
			return
		}
		if r.Header.Get("X-Murilinho-Review") != "1" {
			reject(403)
			return
		}
	} else if r.Method != "GET" {
		reject(405)
		return
	}
	cookie, err := r.Cookie("murilinho_remote")
	if err != nil || g.session(false, cookie.Value) == "" {
		if r.Method == "GET" && path == "/" {
			login(200, "")
			return
		}
		base.Reply(w, 401, Event{"login_required": true, "error": "Sessão expirada. Recarregue a página."})
		return
	}
	if !base.In(path, "/", "/api/state", "/api/settings/parallelism", "/api/settings/updates") && !(r.Method == "POST" && path == "/api/admin") && !panelPath.MatchString(path) && !(r.Method == "GET" && panelRead.MatchString(path)) {
		reject(404)
		return
	}
	var body io.Reader
	if r.Method == "POST" {
		body = io.LimitReader(r.Body, r.ContentLength)
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, g.local+path, body)
	if err != nil {
		reject(400)
		return
	}
	if body != nil {
		req.ContentLength = r.ContentLength
	}
	if c, err := r.Cookie("murilinho_review"); err == nil {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	for _, key := range []string{"Content-Type", "X-Murilinho-Review"} {
		if v := r.Header.Get(key); v != "" {
			req.Header.Set(key, v)
		}
	}
	if origin != "" {
		req.Header.Set("Origin", g.local)
	}
	client := http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		reject(502)
		return
	}
	defer resp.Body.Close()
	for _, key := range []string{"Content-Type", "Content-Security-Policy", "Cache-Control", "X-Content-Type-Options"} {
		if v := resp.Header.Get(key); v != "" {
			h.Set(key, v)
		}
	}
	for _, c := range resp.Cookies() {
		if c.Name == "murilinho_review" {
			c.Secure = true
			http.SetCookie(w, c)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
func remoteRPC(root string, request Event) (Event, error) {
	conn, err := net.DialTimeout("unix", filepath.Join(root, "remote.sock"), time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	if err = json.NewEncoder(conn).Encode(request); err != nil {
		return nil, err
	}
	var result Event
	err = json.NewDecoder(io.LimitReader(conn, 8192)).Decode(&result)
	return result, err
}
func remoteLock(root, key string) (*os.File, error) {
	fd, err := os.OpenFile(filepath.Join(root, key), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(fd.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fd.Close()
		return nil, err
	}
	return fd, nil
}
func remoteControl(conn net.Conn, g *remoteGate, stop context.CancelFunc, start float64) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	var e Event
	if json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&e) != nil {
		return
	}
	g.mu.Lock()
	host := g.host
	if !g.confirmedUntil.After(time.Now()) {
		host = ""
	}
	g.mu.Unlock()
	res := Event{"running": true, "ready": host != "", "pid": os.Getpid(), "started": start, "approval_verification": true}
	if host != "" {
		res["url"] = "https://" + host
	}
	switch e.Str("action") {
	case "verify":
		ok, _ := g.verify(e.Str("candidate"), true)
		res = Event{"verified": ok}
	case "access":
		if host != "" {
			res["password"] = g.pass
		}
	case "status":
	case "stop":
		res["running"] = false
		defer stop()
	default:
		return
	}
	_ = json.NewEncoder(conn).Encode(res)
}
func remoteEnabled(root string) bool {
	_, a := os.Stat(filepath.Join(root, "remote.enabled"))
	_, b := os.Stat(filepath.Join(root, "supervision.disabled"))
	return a == nil && os.IsNotExist(b)
}
func serveRemote(ctx context.Context, root string) error {
	lock, err := remoteLock(root, "remote.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if !remoteEnabled(root) {
		return errors.New("acesso remoto desativado")
	}
	port := 8765
	if db, err := store.OpenReadOnly(filepath.Join(root, "engine.sqlite3")); err == nil {
		var p int
		if db.QueryRow("SELECT value FROM config WHERE key='monitor_port'").Scan(&p) == nil && p > 0 && p <= 65535 {
			port = p
		}
		db.Close()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	parent, err := livePID(root)
	if err != nil {
		return errors.New("controlador indisponível")
	}
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if pid, err := livePID(root); err != nil || pid != parent || !remoteEnabled(root) {
					cancel()
					return
				}
			}
		}
	}()
	g := &remoteGate{pass: base.Random(), local: "http://127.0.0.1:" + strconv.Itoa(port), sessions: map[string]time.Time{}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	path := filepath.Join(root, "remote.sock")
	if s, e := os.Lstat(path); e == nil {
		if s.Mode()&os.ModeSocket == 0 {
			return errors.New("caminho de controle ocupado")
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	ctl, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer ctl.Close()
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	pid := filepath.Join(root, "remote.pid")
	if err = os.WriteFile(pid, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		return err
	}
	defer os.Remove(pid)
	start := store.Now()
	go func() {
		for {
			conn, err := ctl.Accept()
			if err != nil {
				cancel()
				return
			}
			go remoteControl(conn, g, cancel, start)
		}
	}()
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 75 * time.Second, IdleTimeout: 60 * time.Second}
	defer srv.Close()
	go func() { _ = srv.Serve(l); cancel() }()
	go g.monitorLogin(ctx)
	target := "http://" + l.Addr().String()
	cmd := exec.Command("npx", "--yes", "cf@latest", "tunnels", "quick-start", target)
	if cloud, err := exec.LookPath("cloudflared"); err == nil {
		cmd = exec.Command(cloud, "tunnel", "--url", target)
	}
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err = cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			if m := tunnelHost.FindStringSubmatch(sc.Text()); m != nil {
				g.mu.Lock()
				if g.host == "" {
					g.host = m[1]
				}
				g.mu.Unlock()
			}
		}
		if sc.Err() != nil {
			cancel()
		}
		done <- cmd.Wait()
	}()
	select {
	case err = <-done:
		return err
	case <-ctx.Done():
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	return nil
}
func remoteCommand(ctx context.Context, root string, action string) error {
	enabled := filepath.Join(root, "remote.enabled")
	if action == "serve" {
		return serveRemote(ctx, root)
	}
	if !base.In(action, "start", "start-quiet", "stop", "stop-keep", "status", "access") {
		return errors.New("use start, stop, status ou access")
	}
	if action == "stop" || action == "stop-keep" {
		if action == "stop" {
			if err := os.Remove(enabled); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if _, err := remoteRPC(root, Event{"action": "stop"}); err != nil && !os.IsNotExist(err) {
			return err
		}
		for i := 0; i < 80; i++ {
			if _, err := os.Stat(filepath.Join(root, "remote.sock")); os.IsNotExist(err) {
				return nil
			}
			time.Sleep(100 * time.Millisecond)
		}
		return errors.New("túnel ainda está encerrando")
	}
	if action == "start" || action == "start-quiet" {
		if _, err := livePID(root); err != nil {
			return errors.New("controlador indisponível")
		}
		lock, err := remoteLock(root, "remote.start.lock")
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = os.WriteFile(enabled, nil, 0600); err != nil {
			return err
		}
		if !remoteEnabled(root) {
			return errors.New("supervisão desativada")
		}
		if _, err = remoteRPC(root, Event{"action": "status"}); err != nil {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			cmd := exec.Command(exe, "remoto", "serve")
			cmd.Dir = root
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err = cmd.Start(); err != nil {
				return err
			}
			_ = cmd.Process.Release()
		}
		for i := 0; i < 225; i++ {
			r, _ := remoteRPC(root, Event{"action": "status"})
			if r["ready"] == true {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
		status, _ := remoteRPC(root, Event{"action": "status"})
		if !status.Has("ready") {
			return errors.New("acesso externo não confirmado")
		}
		if action == "start-quiet" {
			return nil
		}
		action = "status"
	}
	if action == "access" {
		fi, err := os.Stdout.Stat()
		if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
			return errors.New("acesse a senha somente no terminal local")
		}
	}
	r, err := remoteRPC(root, Event{"action": action})
	if err != nil {
		fmt.Println("off  túnel do painel")
		return nil
	}
	if r["ready"] != true {
		fmt.Println("on   túnel iniciando")
		return nil
	}
	fmt.Println("on   painel remoto: " + r.Str("url"))
	if action == "access" {
		fmt.Println("senha desta execução: " + r.Str("password"))
	}
	return nil
}
