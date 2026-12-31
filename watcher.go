package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func watchHuman(m Event) bool {
	if m.str("user") == "" || m.str("user") == botUser || m.str("user") == "USLACKBOT" || m.has("bot_id") || m.has("bot") || m.has("edited") {
		return false
	}
	switch m.str("subtype") {
	case "", "thread_broadcast", "file_share":
	default:
		return false
	}
	text := strings.TrimSpace(m.str("text"))
	for strings.HasPrefix(text, ">") || strings.HasPrefix(text, "&gt;") {
		text = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(text, ">"), "&gt;"))
	}
	for _, prefix := range []string{"🤖 Claude:", ":robot_face: Claude:", "🤖 Codex:", ":robot_face: Codex:", ":robot_face: Claude, a pedido de", ":robot_face: Codex, a pedido de", ":robot_face: Claude, a pedido do", ":robot_face: Codex, a pedido do"} {
		if strings.HasPrefix(text, prefix) {
			return false
		}
	}
	for _, block := range slackItems(m["blocks"]) {
		if block.str("type") == "context" {
			for _, elem := range slackItems(block["elements"]) {
				if strings.Contains(elem.str("text"), "Enviado pelo Claudinho") || strings.Contains(elem.str("text"), "Enviado pelo Codex") {
					return false
				}
			}
		}
	}
	return true
}

func watchEvent(m Event, ch, thread, kind string) Event {
	if !watchHuman(m) || ch == "" || !slackDecimal.MatchString(m.str("ts")) {
		return nil
	}
	if kind == "request" && m.str("user") != owner {
		return nil
	}
	if kind == "bot_dm" && (ch == botDM || m.str("user") == owner) {
		return nil
	}
	e := slackCopy(m, "ts", "user", "subtype", "attachments", "permalink")
	e["channel"] = ch
	e["kind"] = kind
	e["text"] = m.str("text")
	if thread == "" {
		thread = m.str("thread_ts")
	}
	if thread != "" {
		e["thread_ts"] = thread
	}
	var names []string
	for _, f := range slackItems(m["files"]) {
		names = append(names, f.str("name"))
	}
	if len(names) > 0 {
		e["files"] = names
	}
	return e
}
func watchMention(m Event, ch string, personal bool) Event {
	if ch == botDM || !mention.MatchString(m.str("text")) {
		return nil
	}
	k := "bot_mention"
	if m.str("user") == owner {
		k = "request"
	} else if personal || strings.HasPrefix(ch, "D") {
		return nil
	}
	e := watchEvent(m, ch, m.thread(), k)
	if e != nil && k == "request" {
		e["via"] = "bot_mention"
		if personal {
			e["_personal_dm"] = true
		}
	}
	return e
}
func watchSocketEvent(payload Event) Event {
	if slackTeam == "" || payload.str("team_id") != slackTeam || botAppID == "" || payload.str("api_app_id") != botAppID {
		return nil
	}
	m := slackMap(payload["event"])
	ch := m.str("channel")
	var e Event
	switch m.str("type") {
	case "app_mention":
		e = watchMention(m, ch, m.str("channel_type") == "mpim")
	case "message":
		if m.str("channel_type") != "im" && (ch == "" || ch != workChannel()) {
			return nil
		}
		k := "bot_dm"
		if ownerHome(ch) {
			k = "request"
		}
		e = watchEvent(m, ch, "", k)
	}
	if e != nil {
		e["via_socket"] = true
		if ch == botDM && slackOwnerRequest(e) && (contextRequest.MatchString(e.str("text")) || watchConversation.MatchString(strings.TrimSpace(e.str("text")))) {
			if screen := screenContext(m["app_context"]); len(screen) > 0 {
				e["_screen"] = screen
			}
		}
	}
	return e
}
func watchSave(path string, v any) error {
	var data []byte
	var err error
	if str, ok := v.(string); ok {
		data = []byte(str)
	} else {
		data, err = json.Marshal(v)
		if err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".watch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
func watchLoad(path string, init Event) (Event, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return init, nil
	}
	if err != nil {
		return nil, err
	}
	var e Event
	if json.Unmarshal(data, &e) != nil || e == nil {
		return nil, fmt.Errorf("estado de leitura inválido em %s", filepath.Base(path))
	}
	for k, v := range init {
		if _, ok := e[k]; !ok {
			e[k] = v
		}
	}
	return e, nil
}
func watchCursor(root, name, def string) (string, error) {
	path := filepath.Join(root, name)
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return def, watchSave(path, def)
	}
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(b))
	if !slackDecimal.MatchString(value) {
		return "", errors.New("cursor de leitura inválido")
	}
	return value, nil
}

type slackWatcher struct {
	homeUntil                   atomic.Int64
	db                          *sql.DB
	decisions                   chan Event
	root                        string
	api                         slackRequest
	state, mirror               Event
	selfLast, botLast, baseline string
	ids                         []string
	ack                         chan Event
	mu                          sync.Mutex
	recent                      []string
	connected, publishing       atomic.Bool
}

func newSlackWatcher(root string, api slackRequest, now time.Time) (*slackWatcher, error) {
	stamp := slackStamp(now)
	w := &slackWatcher{root: root, api: api, baseline: slackStamp(now.Add(-48 * time.Hour)), ack: make(chan Event, 128)}
	var err error
	if w.selfLast, err = watchCursor(root, "last_ts", stamp); err != nil {
		return nil, err
	}
	if w.botLast, err = watchCursor(root, "bot_last_ts", stamp); err != nil {
		return nil, err
	}
	if w.state, err = watchLoad(filepath.Join(root, "all_state.json"), Event{"start": stamp, "bm_since": stamp, "own": stamp, "rr": 0, "ch": Event{}, "mt": Event{}, "bt": Event{}}); err != nil {
		return nil, err
	}
	// A newly installed profile must not execute replies sent before enrollment.
	if slackTime(w.state["start"]) > slackTime(w.baseline) {
		w.baseline = w.state.str("start")
	}
	if w.mirror, err = watchLoad(filepath.Join(root, "mirror_threads.json"), Event{"ims": Event{}, "threads": Event{}, "names": Event{}, "pending": Event{}}); err != nil {
		return nil, err
	}
	if !w.mirror.has("floor") {
		w.mirror["floor"] = w.mirror.str("disc")
		if !w.mirror.has("floor") {
			w.mirror["floor"] = stamp
		}
	}
	for _, k := range []string{"ch", "mt", "bt"} {
		if slackMap(w.state[k]) == nil {
			return nil, errors.New("estado de leitura incompleto")
		}
	}
	for _, k := range []string{"ims", "threads", "names", "pending"} {
		if slackMap(w.mirror[k]) == nil {
			return nil, errors.New("estado dos espelhos incompleto")
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "dm_ids.txt")); err == nil {
		w.ids = strings.Fields(string(b))
	}
	return w, w.save()
}
func (w *slackWatcher) save() error {
	for _, item := range []struct {
		name  string
		value any
	}{{"last_ts", w.selfLast}, {"bot_last_ts", w.botLast}, {"all_state.json", w.state}, {"mirror_threads.json", w.mirror}} {
		if err := watchSave(filepath.Join(w.root, item.name), item.value); err != nil {
			return err
		}
	}
	return nil
}

// Socket and polling share this durable append. The cursor advances only after fsync.
func (w *slackWatcher) emit(e Event) error {
	if e == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if slices.Contains(w.recent, e.key()) {
		return nil
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(w.root, "events.log"), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() > 0 {
		var last [1]byte
		if _, err = f.ReadAt(last[:], info.Size()-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			b = append([]byte{'\n'}, b...)
		}
	}
	if _, err = f.Write(append(b, '\n')); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	w.recent = append(w.recent, e.key())
	if len(w.recent) > 1000 {
		w.recent = w.recent[1:]
	}
	if e.has("_menu_click") {
		return nil
	}
	switch e.str("kind") {
	case "request", "bot_mention", "bot_dm":
		if e.str("channel") != selfDM {
			select {
			case w.ack <- e:
			default:
			}
		}
	}
	return nil
}
func (w *slackWatcher) ackLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case update := <-w.decisions:
			method := "chat.update"
			if !update.has("text") {
				method = "chat.delete"
			}
			_, _ = w.api(ctx, "bot_token", method, update)
		case e := <-w.ack:
			a, why := e.decision()
			if why == "acknowledgement" && e.str("channel") == workChannel() {
				_ = slackReaction(ctx, w.api, e, "+1")
			}
			if a != "ignore" {
				_ = slackReaction(ctx, w.api, e, "eyes")
				_, _ = w.api(ctx, "bot_token", "assistant.threads.setStatus", Event{"channel_id": e.str("channel"), "thread_ts": e.thread(), "status": "está pensando…"})
			}
		}
	}
}
func (s Slack) Watch(ctx context.Context, db *sql.DB) error {
	if owner == "" || botDM == "" || botUser == "" {
		return errors.New("perfil Slack incompleto")
	}
	lock, err := os.OpenFile(filepath.Join(s.Root, "watcher.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("watcher já ativo")
	}
	w, err := newSlackWatcher(s.Root, s.request, time.Now())
	if err != nil {
		return err
	}
	w.db = db
	w.decisions = make(chan Event, 32)
	ctx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	failures := make(chan error, 1)
	wg.Add(3)
	// A panic in one part restarts the whole reader, from the saved cursor.
	for _, part := range []func(){func() { w.homeLoop(ctx) }, func() { w.ackLoop(ctx) }, func() { w.sockets(ctx, failures) }} {
		go func() {
			defer wg.Done()
			if err := guarded(func() error { part(); return nil }); err != nil {
				select {
				case failures <- err:
				default:
				}
			}
		}()
	}
	for cycle := 0; ; cycle++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err = w.poll(ctx, cycle)
		wait := 4 * time.Second
		if w.connected.Load() {
			wait = 10 * time.Second
			if workChannel() != "" {
				wait = 5 * time.Second
			}
		}
		var problem *slackProblem
		if err != nil {
			if !errors.As(err, &problem) {
				return err
			}
			if problem.Delay > wait {
				wait = problem.Delay
			}
		}
		if err = w.save(); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-failures:
			return err
		case <-time.After(wait):
		}
	}
}
