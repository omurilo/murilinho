package room

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"murilinho/internal/base"
)

// Limits of what the owner attaches. They are the same of a file from Slack.
const (
	MaxFiles  = 10
	MaxUpload = 50 << 20
	// uploadsLimit bounds the folder, sent or not.
	uploadsLimit = 1 << 30
)

// uploadID is the identity of an attachment of the page. Slack never uses it.
var uploadID = regexp.MustCompile(`^painel-[0-9a-f]{32}$`)

// UploadPath is where an attachment of the page is, or "" for any other file.
func UploadPath(dir, id string) string {
	if !uploadID.MatchString(id) {
		return ""
	}
	return filepath.Join(dir, strings.TrimPrefix(id, "painel-"))
}

// Receive keeps the content of an attachment until the message that uses it.
func (r *Room) Receive(in io.Reader) (string, int64, error) {
	if r.Dir == "" {
		return "", 0, errors.New("conversa: sem pasta de anexos")
	}
	if err := os.MkdirAll(r.Dir, 0700); err != nil {
		return "", 0, err
	}
	var used int64
	list, err := os.ReadDir(r.Dir)
	if err != nil {
		return "", 0, err
	}
	for _, f := range list {
		if info, err := f.Info(); err == nil {
			used += info.Size()
		}
	}
	if used >= uploadsLimit {
		return "", 0, Refused("A pasta de anexos está cheia. Os antigos saem sozinhos depois de 7 dias.")
	}
	id := fmt.Sprintf("painel-%.16x", sha256.Sum256([]byte(base.Random())))
	path := UploadPath(r.Dir, id)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", 0, err
	}
	n, err := io.Copy(f, io.LimitReader(in, MaxUpload+1))
	if e := f.Close(); err == nil {
		err = e
	}
	switch {
	case err != nil:
		err = Refused("O envio do arquivo foi interrompido. Tente de novo.")
	case n == 0:
		err = Refused("O arquivo está vazio.")
	case n > MaxUpload:
		err = Refused("O arquivo passa de 50 MB.")
	}
	if err != nil {
		_ = os.Remove(path)
		return "", 0, err
	}
	return id, n, nil
}

// attached checks what the message says it carries against what was received.
func (r *Room) attached(files []Event) ([]Event, error) {
	if len(files) > MaxFiles {
		return nil, Refused(fmt.Sprintf("Envie até %d arquivos por mensagem.", MaxFiles))
	}
	var out []Event
	seen := map[string]bool{}
	for _, f := range files {
		id := f.Str("id")
		path := UploadPath(r.Dir, id)
		if path == "" || seen[id] {
			return nil, Refused("Anexo inválido. Anexe o arquivo de novo.")
		}
		seen[id] = true
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil, Refused("Um anexo não está mais aqui. Anexe o arquivo de novo.")
		}
		name := shownName(f.Str("name"))
		kind := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
		out = append(out, Event{"id": id, "name": name, "mimetype": strings.Split(kind, ";")[0], "size": info.Size()})
	}
	return out, nil
}

func shownName(s string) string {
	s = strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || c == '/' || c == '\\' || c == utf8.RuneError {
			return -1
		}
		return c
	}, s))
	if s == "" {
		return "arquivo"
	}
	if c := []rune(s); len(c) > 120 {
		s = string(c[len(c)-120:])
	}
	return s
}

func keepFiles(tx *sql.Tx, ts string, files []Event) error {
	for _, f := range files {
		// An attachment belongs to one message.
		if _, err := tx.Exec("INSERT INTO room_files(id,ts,name,mime,size) VALUES(?,?,?,?,?)", f["id"], ts, f["name"], f["mimetype"], f["size"]); err != nil {
			return Refused("Este anexo já foi enviado. Anexe o arquivo de novo.")
		}
	}
	return nil
}

// withFiles adds to each message what the owner attached to it.
func (r *Room) withFiles(thread string, rows []Event) error {
	where, args := "", []any{}
	if thread != "" {
		where, args = " WHERE ts IN (SELECT ts FROM room_messages WHERE thread=?)", append(args, thread)
	}
	files, err := r.rows("SELECT id,ts,name,mime mimetype,size FROM room_files"+where+" ORDER BY rowid", args...)
	if err != nil {
		return err
	}
	by := map[string][]Event{}
	for _, f := range files {
		ts := f.Str("ts")
		delete(f, "ts")
		by[ts] = append(by[ts], f)
	}
	for _, m := range rows {
		if list := by[m.Str("ts")]; list != nil {
			m["files"] = list
		}
	}
	return nil
}

// CleanUploads deletes old attachments, sent or not, and keeps the record.
func CleanUploads(dir string, before time.Time) error {
	list, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, f := range list {
		info, err := f.Info()
		if err != nil || !info.Mode().IsRegular() || UploadPath(dir, "painel-"+f.Name()) == "" || info.ModTime().After(before) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, f.Name())); err != nil {
			return err
		}
	}
	return nil
}
