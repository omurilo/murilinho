package panel

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/room"
)

// Talks are the routes of the conversation. Reading also needs the login: the
// answers may hold private data, and the rest of the page does not show them.
var Talks = regexp.MustCompile(`^/api/talk(?:/[0-9]{10}\.[0-9]{6}|/files/[1-9][0-9]{0,17}|/upload)?$`)

// UploadRoute receives one attachment, the only request that may be large.
const UploadRoute = "/api/talk/upload"

const talkCookie = "murilinho_talk"

func (h Program) talk(w http.ResponseWriter, r *http.Request, nonce string) {
	reject := func(code int, msg string) { base.Reply(w, code, Event{"error": msg}) }
	if h.Room == nil {
		reject(404, "Conversa indisponível.")
		return
	}
	token := ""
	if c, err := r.Cookie(talkCookie); err == nil {
		token = c.Value
	}
	path := r.URL.Path
	var in Event
	if path == UploadRoute {
		h.receive(w, r, nonce, token)
		return
	}
	if r.Method == "POST" {
		// A message may be long, and JSON escapes make it longer.
		p, code, why := body(w, r, nonce, 6*room.TextLimit)
		if p == nil {
			reject(code, why)
			return
		}
		in = p
	} else if r.Method != "GET" {
		reject(405, "Método inválido.")
		return
	}
	if in.Str("action") == "login" && path == "/api/talk" {
		token, err := h.Room.Login(in.Str("password"))
		if err != nil {
			h.refuse(w, err)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: talkCookie, Value: token, Path: "/", MaxAge: int(room.SessionTime().Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode})
		base.Reply(w, 200, Event{"ok": true})
		return
	}
	if !h.Room.Open(token) {
		base.Reply(w, 401, Event{"locked": true, "password": h.Room.Ready(), "error": "Entre com a senha do painel."})
		return
	}
	var out Event
	var err error
	thread := strings.TrimPrefix(strings.TrimPrefix(path, "/api/talk"), "/")
	switch {
	case strings.HasPrefix(thread, "files/"):
		if r.Method != "GET" {
			reject(405, "Método inválido.")
			return
		}
		h.sendFile(w, r, strings.TrimPrefix(thread, "files/"))
		return
	case r.Method == "GET" && thread == "":
		var list []Event
		list, err = h.Room.Threads("", false)
		out = Event{"threads": list}
	case r.Method == "GET":
		out, err = h.Room.Messages(thread)
	case in.Str("action") == "logout":
		err = h.Room.Logout(token)
		http.SetCookie(w, &http.Cookie{Name: talkCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		out = Event{"ok": true}
	case in.Str("action") == "say":
		var ts string
		if ts, err = h.Room.Say(thread, in.Str("text"), base.Items(in["files"]), h.Queue); thread == "" {
			thread = ts
		}
		out = Event{"ok": true, "thread": thread, "ts": ts}
	case in.Str("action") == "find":
		// By POST, so what is searched never stays in an address.
		var list []Event
		list, err = h.Room.Threads(base.Clip(in.Str("text"), 200), in["archived"] == true)
		out = Event{"threads": list}
	case in.Str("action") == "arrange" && thread != "":
		err = h.Room.Arrange(thread, in.Str("what"), in.Str("title"))
		out = Event{"ok": true}
	case in.Str("action") == "click":
		var payload Event
		if payload, err = h.Room.Click(in.Str("ts"), in.Str("button"), in.Str("value")); err == nil {
			err = h.Click(r.Context(), payload)
		}
		out = Event{"ok": true}
	default:
		reject(400, "Ação inválida.")
		return
	}
	if err != nil {
		h.refuse(w, err)
		return
	}
	base.Reply(w, 200, out)
}

// receive keeps an attachment. The name comes later, with the message.
func (h Program) receive(w http.ResponseWriter, r *http.Request, nonce, token string) {
	reject := func(code int, msg string) { base.Reply(w, code, Event{"error": msg}) }
	switch {
	case r.Method != "POST":
		reject(405, "Método inválido.")
		return
	case !ownPage(r, nonce):
		reject(403, "Recarregue o painel antes de alterar dados.")
		return
	case r.Header.Get("Content-Type") != "application/octet-stream":
		reject(415, "Formato inválido.")
		return
	case !h.Room.Open(token):
		base.Reply(w, 401, Event{"locked": true, "password": h.Room.Ready(), "error": "Entre com a senha do painel."})
		return
	case r.ContentLength > room.MaxUpload:
		reject(409, "O arquivo passa de 50 MB.")
		return
	case r.ContentLength <= 0 || len(r.TransferEncoding) > 0:
		reject(400, "O arquivo está vazio.")
		return
	}
	// A phone may take minutes to send what the other routes never receive.
	limit := http.NewResponseController(w)
	_ = limit.SetReadDeadline(time.Now().Add(UploadTime))
	_ = limit.SetWriteDeadline(time.Now().Add(UploadTime + 30*time.Second))
	id, size, err := h.Room.Receive(http.MaxBytesReader(w, r.Body, room.MaxUpload))
	if err != nil {
		h.refuse(w, err)
		return
	}
	base.Reply(w, 200, Event{"id": id, "size": size})
}

// UploadTime is how long an attachment may take to arrive.
const UploadTime = 10 * time.Minute

func (h Program) refuse(w http.ResponseWriter, err error) {
	var known room.Refused
	var refused approval.Refused
	switch {
	case errors.As(err, &known), errors.As(err, &refused):
		base.Reply(w, 409, Event{"error": err.Error()})
	default:
		base.Reply(w, 503, Event{"error": "Não consegui registrar agora. Confira a conversa antes de repetir."})
	}
}

// sendFile downloads a file the bot attached to an answer.
func (h Program) sendFile(w http.ResponseWriter, r *http.Request, raw string) {
	id, _ := strconv.ParseInt(raw, 10, 64)
	path, name, err := h.Room.File(id)
	if err != nil {
		h.refuse(w, err)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		h.refuse(w, room.Refused("Este arquivo já foi apagado da pasta do pedido."))
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		h.refuse(w, room.Refused("Arquivo indisponível."))
		return
	}
	// Never shown inside the page: a file is content, not part of the panel.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", escapeName(name)))
	http.ServeContent(w, r, "", info.ModTime(), f)
}

func escapeName(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
