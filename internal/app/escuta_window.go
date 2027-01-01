package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// The Escuta on Linux is an app: a native window (escuta/linux/janela.c) around
// a page served by the command that the owner runs. The panel cannot do this work: any program of
// the computer reaches it. This page opens only with a code that the command
// creates, that works once and expires in a minute.
//
//go:embed web/escuta.html
var escutaHTML string

const (
	windowCode  = time.Minute
	windowLines = 400
)

type escutaWindow struct {
	desk  escutaDesk
	drive escutaDrive
	port  int
	begin func(ctx context.Context, app, lang, terms string, mic bool) (*capture, error)
	apps  func(context.Context) ([]string, error)
	quit  context.CancelFunc

	mu       sync.Mutex
	cookie   string
	codes    map[string]time.Time
	phase    string
	app      string
	mic      bool
	lines    []string
	partial  string
	total    time.Duration
	since    time.Time
	note     string
	last     string // the session that just ended
	commands chan escutaCommand
	sessions []Event
	stale    bool
	working  bool
	front    io.Writer // the native window, while it is open
}

func newEscutaWindow(d escutaDesk, port int, quit context.CancelFunc) *escutaWindow {
	w := &escutaWindow{desk: d, drive: newEscutaDrive(d.folder), port: port, quit: quit, cookie: panelRandom(), codes: map[string]time.Time{}, sessions: []Event{}, phase: "idle", stale: true}
	w.begin = d.begin
	w.apps = soundApps
	return w
}

// address makes a link that opens the page once.
func (w *escutaWindow) address() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	code := panelRandom()
	w.codes[code] = time.Now().Add(windowCode)
	return fmt.Sprintf("http://127.0.0.1:%d/?codigo=%s", w.port, code)
}

func (w *escutaWindow) enter(code string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	until, ok := w.codes[code]
	delete(w.codes, code)
	return ok && time.Now().Before(until)
}

// setPhase follows the recording, and keeps how long it has been on.
func (w *escutaWindow) setPhase(v string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.move(v)
}

// move is setPhase for who already holds the lock.
func (w *escutaWindow) move(v string) {
	if v != w.phase {
		if w.phase == "recording" {
			w.total += time.Since(w.since)
		}
		if v == "recording" {
			w.since = time.Now()
		}
		w.phase = v
	}
	w.desk.phase(v)
}

func (w *escutaWindow) say(line, partial string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partial = partial
	if line != "" && !strings.HasPrefix(line, "--") {
		w.lines = append(w.lines, line)
	}
}

func (w *escutaWindow) busy() bool { return w.phase != "idle" }

func (w *escutaWindow) start(p Event) error {
	app, lang, terms, mic := p.str("app"), p.str("lang"), strings.TrimSpace(p.str("terms")), p["mic"] == true
	if p["consent"] != true {
		return errors.New("confirme que todos sabem e concordam")
	}
	w.mu.Lock()
	if w.busy() {
		w.mu.Unlock()
		return errors.New("já há uma gravação em andamento")
	}
	w.phase = "starting"
	w.mu.Unlock()
	c, err := w.begin(context.Background(), app, lang, terms, mic)
	if err != nil {
		w.mu.Lock()
		w.phase = "idle"
		w.mu.Unlock()
		return err
	}
	commands := make(chan escutaCommand)
	w.mu.Lock()
	w.app, w.mic, w.lines, w.partial, w.note, w.last, w.total, w.commands = c.app, mic, nil, "", "", "", 0, commands
	w.mu.Unlock()
	c.say, c.phase = w.say, func(v string) {
		if v != "idle" { // the session is only ready when run returns
			w.setPhase(v)
		}
	}
	go func() {
		why, err := c.run(context.Background(), commands)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.move("idle")
		w.partial, w.last, w.stale, w.commands = "", c.archive.id, true, nil
		switch {
		case err != nil:
			w.note = "A gravação parou: " + err.Error() + ". O que já tinha sido ouvido está salvo."
		case why != "" && why != "parada":
			w.note = "A gravação terminou porque " + why + "."
		}
	}()
	return nil
}

func (w *escutaWindow) tell(cmd escutaCommand) error {
	w.mu.Lock()
	commands, phase := w.commands, w.phase
	w.mu.Unlock()
	if commands == nil || !panelIn(phase, "recording", "paused") {
		return errors.New("nada está sendo gravado agora")
	}
	select {
	case commands <- cmd:
		return nil
	case <-time.After(3 * time.Second):
		return errors.New("a gravação está mudando de estado. Tente de novo")
	}
}

func (w *escutaWindow) key() ([]byte, error) { return w.desk.keys.get("archive-v1", false) }

func (w *escutaWindow) list() []Event {
	key, err := w.key()
	if err != nil {
		return []Event{}
	}
	out := []Event{}
	ids, list, _ := escutaSessions(w.desk.folder, key)
	for i, r := range list {
		out = append(out, Event{"id": ids[i], "when": r.when().Unix(), "source": r.Source, "phrases": len(r.Phrases), "closed": r.Closed, "revised": r.Revision != nil})
	}
	return out
}

func (w *escutaWindow) state() Event {
	missing := []string{}
	for _, name := range []string{"pactl", "parec"} {
		if _, err := exec.LookPath(name); err != nil {
			missing = append(missing, name)
		}
	}
	_, rclone := exec.LookPath("rclone")
	w.mu.Lock()
	defer w.mu.Unlock()
	// A session that ends while the list is read asks for another reading.
	for w.stale && !w.busy() {
		w.stale = false
		w.mu.Unlock()
		list := w.list()
		w.mu.Lock()
		w.sessions = list
	}
	total := w.total
	if w.phase == "recording" {
		total += time.Since(w.since)
	}
	lines := append([]string{}, w.lines[max(0, len(w.lines)-windowLines):]...)
	return Event{"phase": w.phase, "app": w.app, "mic": w.mic, "seconds": int(total.Seconds()), "lines": lines, "partial": w.partial, "note": w.note, "last": w.last, "sessions": w.sessions, "working": w.working,
		"missing": missing, "rclone": rclone == nil, "drive": w.drive.connected()}
}

func (w *escutaWindow) session(id string) (*escutaArchive, escutaRecording, error) {
	key, err := w.key()
	if err != nil {
		return nil, escutaRecording{}, err
	}
	a, err := openEscuta(w.desk.folder, id, key)
	if err != nil {
		return nil, escutaRecording{}, err
	}
	r, err := a.load()
	return a, r, err
}

func orderedPhrases(r escutaRecording) []escutaPhrase {
	list := slices.Clone(r.Phrases)
	slices.SortStableFunc(list, func(a, b escutaPhrase) int { return int((a.Start - b.Start) * 1000) })
	return list
}

// alone runs one slow action at a time, so two clicks do not send two copies.
func (w *escutaWindow) alone(fn func() (Event, error)) (Event, error) {
	w.mu.Lock()
	if w.working {
		w.mu.Unlock()
		return nil, errors.New("espere a ação anterior terminar")
	}
	w.working = true
	w.mu.Unlock()
	defer func() { w.mu.Lock(); w.working, w.stale = false, true; w.mu.Unlock() }()
	return fn()
}

func (w *escutaWindow) changed() {
	w.mu.Lock()
	w.stale = true
	w.mu.Unlock()
}

func (w *escutaWindow) act(ctx context.Context, path string, p Event) (Event, error) {
	id, action := "", path
	if rest, ok := strings.CutPrefix(path, "session/"); ok {
		id, action, _ = strings.Cut(rest, "/")
	}
	switch action {
	case "start":
		return Event{}, w.start(p)
	case "pause":
		return Event{}, w.tell(escutaToggle)
	case "finish":
		return Event{}, w.tell(escutaFinish)
	case "close":
		w.mu.Lock()
		busy := w.busy() || w.working
		w.mu.Unlock()
		if busy {
			return nil, errors.New("encerre a gravação antes de fechar")
		}
		time.AfterFunc(300*time.Millisecond, w.quit)
		return Event{}, nil
	case "drive/connect":
		return w.alone(func() (Event, error) { return Event{}, w.drive.connect(ctx) })
	case "drive/restore":
		return w.alone(func() (Event, error) {
			key, err := w.key()
			if err != nil {
				return nil, err
			}
			id, err := w.drive.restore(ctx, p.str("name"), key)
			return Event{"id": id}, err
		})
	case "save":
		text := strings.TrimRight(p.str("text"), "\n")
		if !utf8.ValidString(text) {
			return nil, errors.New("texto inválido")
		}
		a, r, err := w.session(id)
		if err != nil {
			return nil, err
		}
		r.Revision = &text
		defer w.changed()
		return Event{}, a.save(r)
	case "drive":
		a, _, err := w.session(id)
		if err != nil {
			return nil, err
		}
		return w.alone(func() (Event, error) { return Event{}, w.drive.save(ctx, a) })
	case "delete":
		a, _, err := w.session(id)
		if err != nil {
			return nil, err
		}
		if p["confirm"] != true {
			return nil, errors.New("confirme para apagar")
		}
		defer w.changed()
		return Event{}, os.RemoveAll(a.dir)
	case "export":
		a, _, err := w.session(id)
		if err != nil {
			return nil, err
		}
		signer, err := w.desk.keys.signer()
		if err != nil {
			return nil, err
		}
		data, err := a.signed(strings.TrimSpace(p.str("request")), signer)
		return Event{"text": string(data)}, err
	}
	return nil, errUnknownRoute
}

var errUnknownRoute = errors.New("não encontrado")

func (w *escutaWindow) read(ctx context.Context, path string) (any, error) {
	switch {
	case path == "state":
		return w.state(), nil
	case path == "sources":
		names, err := w.apps(ctx)
		return Event{"apps": names}, err
	case path == "key":
		signer, err := w.desk.keys.signer()
		if err != nil {
			return nil, err
		}
		return Event{"key": base64.StdEncoding.EncodeToString(signer.Public().(ed25519.PublicKey))}, nil
	case path == "drive":
		names, err := w.drive.list(ctx)
		out := []Event{}
		for _, n := range names {
			out = append(out, Event{"name": n, "when": driveWhen(n).Unix()})
		}
		return Event{"copies": out}, err
	case strings.HasPrefix(path, "session/"):
		_, r, err := w.session(strings.TrimPrefix(path, "session/"))
		if err != nil {
			return nil, err
		}
		phrases := []Event{}
		for _, p := range orderedPhrases(r) {
			phrases = append(phrases, Event{"at": clockText(p.Start), "track": p.Track, "text": p.Text})
		}
		return Event{"when": r.when().Unix(), "source": r.Source, "closed": r.Closed, "revised": r.Revision != nil, "phrases": phrases, "text": r.text(), "original": r.transcript()}, nil
	}
	return nil, errUnknownRoute
}

func (w *escutaWindow) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	h := out.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; media-src blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	host := "127.0.0.1:" + strconv.Itoa(w.port)
	deny := func(code int, text string) { panelReply(out, code, Event{"error": text}) }
	if r.Host != host {
		deny(403, "Endereço inválido.")
		return
	}
	if r.Method == "GET" && r.URL.Path == "/" && r.URL.Query().Has("codigo") {
		if !w.enter(r.URL.Query().Get("codigo")) {
			h.Set("Content-Type", "text/plain; charset=utf-8")
			out.WriteHeader(403)
			_, _ = io.WriteString(out, "Este endereço já foi usado ou venceu. Abra de novo pelo menu de aplicativos.")
			return
		}
		http.SetCookie(out, &http.Cookie{Name: "murilinho_escuta", Value: w.cookie, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
		h.Set("Content-Type", "text/html; charset=utf-8")
		// A redirect would lose the strict cookie when another program opened the
		// browser, so the page itself moves on.
		_, _ = io.WriteString(out, `<!DOCTYPE html><meta charset="utf-8"><title>Murilinho Escuta</title><script>location.replace('/')</script>`)
		return
	}
	if c, err := r.Cookie("murilinho_escuta"); err != nil || !panelEqual(c.Value, w.cookie) {
		deny(403, "Abra pelo menu de aplicativos ou com murilinho escuta open.")
		return
	}
	if r.URL.Path == "/" && r.Method == "GET" {
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(out, escutaHTML)
		return
	}
	path, ok := strings.CutPrefix(r.URL.Path, "/api/")
	if !ok {
		deny(404, "Não encontrado.")
		return
	}
	answer := func(v any, err error) {
		switch {
		case err == errUnknownRoute:
			deny(404, "Não encontrado.")
		case err != nil:
			text := []rune(err.Error())
			deny(409, strings.ToUpper(string(text[:1]))+string(text[1:])+".")
		default:
			panelReply(out, 200, v)
		}
	}
	if r.Method == "GET" {
		if rest, ok := strings.CutPrefix(path, "audio/"); ok {
			w.audio(out, r, rest, answer)
			return
		}
		if id, ok := strings.CutPrefix(path, "pack/"); ok {
			w.pack(out, id, answer)
			return
		}
		answer(w.read(r.Context(), path))
		return
	}
	if r.Method != "POST" || r.Header.Get("Origin") != "http://"+host || r.Header.Get("X-Murilinho-Escuta") != "1" {
		deny(403, "Recarregue a página.")
		return
	}
	if path == "restore" {
		answer(w.alone(func() (Event, error) {
			key, err := w.key()
			if err != nil {
				return nil, err
			}
			id, err := restoreEscuta(http.MaxBytesReader(out, r.Body, 2<<30), w.desk.folder, key)
			return Event{"id": id}, err
		}))
		return
	}
	var p Event
	if err := json.NewDecoder(http.MaxBytesReader(out, r.Body, 8<<20)).Decode(&p); err != nil {
		deny(400, "Pedido inválido.")
		return
	}
	// A slow action goes on if the page is closed.
	answer(w.act(context.WithoutCancel(r.Context()), path, p))
}

func (w *escutaWindow) audio(out http.ResponseWriter, r *http.Request, rest string, answer func(any, error)) {
	id, number, _ := strings.Cut(rest, "/")
	a, rec, err := w.session(id)
	if err != nil {
		answer(nil, err)
		return
	}
	list := orderedPhrases(rec)
	n, err := strconv.Atoi(number)
	if err != nil || n < 0 || n >= len(list) {
		answer(nil, errUnknownRoute)
		return
	}
	pcm, err := a.excerpt(list[n], rec)
	if err != nil {
		answer(nil, err)
		return
	}
	out.Header().Set("Content-Type", "audio/wav")
	_, _ = out.Write(wavFile(pcm))
}

func (w *escutaWindow) pack(out http.ResponseWriter, id string, answer func(any, error)) {
	a, _, err := w.session(id)
	if err == nil {
		// Check the whole session before sending the first byte.
		_, _, err = a.snapshot(io.Discard)
	}
	if err != nil {
		answer(nil, err)
		return
	}
	out.Header().Set("Content-Type", "application/octet-stream")
	_, _, _ = a.snapshot(out)
}

// openWindow shows the window. A second call only brings another page to the
// one that is running.
func (d escutaDesk) openWindow(ctx context.Context) error {
	if err := os.MkdirAll(d.folder, 0700); err != nil {
		return err
	}
	socket := filepath.Join(d.folder, "janela.sock")
	lock, err := os.OpenFile(filepath.Join(d.folder, "janela.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		conn, err := net.DialTimeout("unix", socket, 2*time.Second)
		if err != nil {
			return errors.New("o app está abrindo. Tente de novo em instantes")
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err = bufio.NewReader(conn).ReadString('\n'); err != nil {
			return errors.New("o app aberto não respondeu")
		}
		return nil
	}
	ctx, quit := context.WithCancel(ctx)
	defer quit()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	w := newEscutaWindow(d, l.Addr().(*net.TCPAddr).Port, quit)
	_ = os.Remove(socket)
	side, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer side.Close()
	go func() {
		for {
			conn, err := side.Accept()
			if err != nil {
				return
			}
			w.raise()
			_, _ = io.WriteString(conn, "ok\n")
			conn.Close()
		}
	}()
	srv := &http.Server{Handler: w, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	failed := w.native(ctx, d.app())
	// What is being recorded is saved before leaving.
	if w.tell(escutaFinish) == nil {
		fmt.Fprintln(d.out, "Salvando a gravação.")
		for range 600 {
			w.mu.Lock()
			busy := w.busy()
			w.mu.Unlock()
			if !busy {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	end, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(end)
	return failed
}

func (d escutaDesk) app() string { return filepath.Join(d.engine(), "escuta-janela") }

const noLibrary = "falta a biblioteca que desenha o app. Instale libwebkit2gtk-4.1-0 (Ubuntu e Debian), webkit2gtk4.1 (Fedora) ou webkit2gtk-4.1 (Arch)"

// opens tells why the app cannot open here. Without an address it only loads
// its libraries and leaves.
func (d escutaDesk) opens() error {
	return appFailure(exec.Command(d.app()).Run())
}

func appFailure(err error) error {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &exit):
		return errors.New("o app não está instalado. Rode murilinho escuta install")
	case exit.ExitCode() == 127:
		return errors.New(noLibrary)
	case exit.ExitCode() == 3:
		return errors.New("não há tela para abrir o app. No terminal, use murilinho escuta record")
	case exit.ExitCode() == 2:
		return nil // it opened and had nothing to show
	}
	return errors.New("o app fechou com erro")
}

// native runs the app until the owner closes it.
func (w *escutaWindow) native(ctx context.Context, program string) error {
	cmd := exec.Command(program)
	// Closing the input asks the app to leave, even if this process dies.
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return appFailure(err)
	}
	// The address goes through the pipe, out of the list of processes.
	if _, err = io.WriteString(in, w.address()+"\n"); err == nil {
		w.mu.Lock()
		w.front = in
		w.mu.Unlock()
	}
	stop := context.AfterFunc(ctx, func() { in.Close() })
	err = cmd.Wait()
	stop()
	w.mu.Lock()
	w.front = nil
	w.mu.Unlock()
	return appFailure(err)
}

// raise brings the app to the front, if it is open.
func (w *escutaWindow) raise() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.front == nil {
		return false
	}
	_, err := io.WriteString(w.front, "mostrar\n")
	return err == nil
}

const escutaIcon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64" rx="15" fill="#c01667"/><path d="M14 28v8M23 20v24M32 13v38M41 20v24M50 28v8" stroke="#fff" stroke-width="5" stroke-linecap="round"/></svg>`

// placeShortcut puts the Escuta in the menu of applications.
func placeShortcut(data, exe string) error {
	if strings.ContainsAny(exe, "\n\r") {
		return errors.New("caminho inválido")
	}
	quoted := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", "$", `\\$`, "%", "%%").Replace(exe)
	entry := "[Desktop Entry]\nType=Application\nName=Murilinho Escuta\nComment=Transcreve chamadas neste computador\nExec=\"" + quoted + "\" escuta open\nIcon=murilinho-escuta\nTerminal=false\nCategories=AudioVideo;Audio;\n"
	for path, text := range map[string]string{
		filepath.Join(data, "applications", "murilinho-escuta.desktop"):                     entry,
		filepath.Join(data, "icons", "hicolor", "scalable", "apps", "murilinho-escuta.svg"): escutaIcon,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, []byte(text)) {
			continue
		}
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			return err
		}
	}
	return nil
}

// refreshListener brings the transcriber that this version needs, only where
// the owner already installed one.
func refreshListener(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	folder, err := escutaFolder()
	if err != nil || !listenerOld(folder) {
		return err
	}
	return installListener(ctx)
}
