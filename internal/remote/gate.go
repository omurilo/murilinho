package remote

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"murilinho/internal/base"
)

const loginPage = `<!doctype html><html lang="pt-BR"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Entrar · %s</title><style>body{background:#100c0e;color:#f4edef;font:16px system-ui;display:grid;place-items:center;min-height:95dvh}main{max-width:380px;padding:32px;background:#1a1416;border-radius:16px}label{display:block;margin-bottom:10px}input,button{font:inherit;padding:12px;width:100%%;box-sizing:border-box;border-radius:10px;border:1px solid #ffffff29;background:#221a1d;color:#fff}button{background:#f33690;color:#100c0e;margin:14px auto;font-weight:700}</style><main><h1>%s</h1><p>Entre com a senha desta execução para acessar o painel.</p><p role="alert">%s</p><form method="post" action="/_login"><input type="hidden" name="next"><label for="password">Senha de acesso</label><input type="password" id="password" name="password" autocomplete="current-password" required maxlength="200" autofocus><button>Entrar no painel</button></form><script nonce="%s">const next=/^#job-[1-9][0-9]*$/.test(location.hash)?location.hash:''; document.querySelector('[name=next]').value=next;document.querySelector('form').action='/_login'+next;</script><p>A sessão dura até 12 horas. Reiniciar o acesso remoto gera uma nova senha.</p></main></html>`

var jobRoute = regexp.MustCompile("^#job-[1-9][0-9]*$")

type gate struct {
	confirmedUntil          time.Time
	mu                      sync.Mutex
	host, pass, local       string
	site                    Access
	sessions                map[string]time.Time
	failures, verifications []time.Time
}

func (g *gate) verify(pass string, approval bool) (bool, bool) {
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
func (g *gate) getHost() string { g.mu.Lock(); defer g.mu.Unlock(); return g.host }
func (g *gate) session(create bool, token string) string {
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
func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
		name := html.EscapeString(g.site.Name())
		_, _ = fmt.Fprintf(w, loginPage, name, name, msg, nonce)
	}
	host := g.getHost()
	origin := r.Header.Get("Origin")
	path := r.URL.RequestURI()
	large := r.Method == "POST" && g.site.Upload != "" && path == g.site.Upload
	if host == "" || r.Host != host || len(r.Header.Values("Origin")) > 1 || origin != "" && origin != "https://"+host {
		reject(403)
		return
	}
	if r.Method == "POST" {
		if origin != "https://"+host || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			reject(403)
			return
		}
		limit := int64(80000)
		if large {
			limit = g.site.UploadSize
		}
		if r.ContentLength < 1 || r.ContentLength > limit || len(r.TransferEncoding) > 0 {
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
			if next := r.PostForm.Get("next"); jobRoute.MatchString(next) {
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
	if !g.site.Serves(r.Method, path) {
		reject(404)
		return
	}
	wait := 60 * time.Second
	if large {
		// Only after the login: a phone may take minutes to send a file.
		wait = g.site.UploadTime + 30*time.Second
		limit := http.NewResponseController(w)
		_ = limit.SetReadDeadline(time.Now().Add(g.site.UploadTime))
		_ = limit.SetWriteDeadline(time.Now().Add(wait))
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
	for _, name := range panelCookies {
		if c, err := r.Cookie(name); err == nil {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	for _, key := range []string{"Content-Type", "X-Murilinho-Review"} {
		if v := r.Header.Get(key); v != "" {
			req.Header.Set(key, v)
		}
	}
	if origin != "" {
		req.Header.Set("Origin", g.local)
	}
	client := http.Client{Timeout: wait, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		reject(502)
		return
	}
	defer resp.Body.Close()
	for _, key := range []string{"Content-Type", "Content-Security-Policy", "Cache-Control", "X-Content-Type-Options", "Content-Disposition"} {
		if v := resp.Header.Get(key); v != "" {
			h.Set(key, v)
		}
	}
	for _, c := range resp.Cookies() {
		if base.In(c.Name, panelCookies...) {
			c.Secure = true
			http.SetCookie(w, c)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// panelCookies belong to the panel: the page that is open and the login of the
// conversation. The cookie of this gate never passes.
var panelCookies = []string{"murilinho_review", "murilinho_talk"}

func checkLogin(ctx context.Context, client *http.Client, address string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16384))
	return err == nil && strings.Contains(string(body), `action="/_login"`) && strings.Contains(string(body), `name="password"`)
}

func (g *gate) monitorLogin(ctx context.Context) {
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for ctx.Err() == nil {
		delay := time.Second
		host := g.getHost()
		if host != "" {
			ok := checkLogin(ctx, client, "https://"+host+"/")
			g.mu.Lock()
			if ok {
				g.confirmedUntil = time.Now().Add(45 * time.Second)
				delay = 30 * time.Second
			} else {
				g.confirmedUntil = time.Time{}
				delay = 8 * time.Second
			}
			g.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
