package app

import (
	"context"
	"path"
	"strings"
	"sync"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
)

// narrator shows what the engine is doing as the thread status. The status is
// temporary: Slack drops it when the answer arrives, so nothing piles up.
type narrator struct {
	set         func(string)
	open        bool // a thread only the owner's home sees gets the details
	every       time.Duration
	tail        func() string // who waits for this request
	mu          sync.Mutex
	phase, step string
	hold        string
}

const (
	idleStatus = "está pensando…"
	busyStatus = "está trabalhando…"
)

const narratePrompt = "\nNARRACAO. Antes de cada etapa, escreva uma frase curta em português dizendo o que vai fazer. Ela aparece como status temporário na thread e some no fim. Escreva em português também o campo description das ferramentas: é o que o proprietário lê quando precisa aprovar."

func (r Runtime) narrate(e Event) *narrator {
	// Read the event here: the status goroutine runs while the history reader
	// writes to the same map, and Go kills the whole process on that race.
	channel, thread, conversation := e.Str("channel"), event.Thread(e), event.Conversation(e)
	return &narrator{open: event.FromOwner(e) && event.OwnerHome(channel), every: 2 * time.Second, tail: func() string { return r.behind(conversation) }, set: func(status string) {
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_, _ = (slack.Client{Root: r.Root}).Call(ctx, "assistant.threads.setStatus", Event{"channel_id": channel, "thread_ts": thread, "status": status})
	}}
}

// start keeps the status alive, because Slack removes it after two minutes and
// whenever the bot posts. The returned function waits for the last call, so a
// late status never lands after the answer.
func (n *narrator) start() func() {
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(n.every)
		defer tick.Stop()
		var last string
		var at time.Time
		for {
			text, fresh := n.current()
			if n.open && n.tail != nil {
				text += n.tail()
			}
			if text != last || time.Since(at) > fresh {
				n.set(text)
				last, at = text, time.Now()
			}
			select {
			case <-quit:
				return
			case <-tick.C:
			}
		}
	}()
	return func() { close(quit); <-done }
}

func (n *narrator) current() (string, time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.hold != "":
		// The approval message has just cleared the status.
		return n.hold, 10 * time.Second
	case n.phase == "" && n.step == "":
		return idleStatus, time.Minute
	case !n.open:
		return busyStatus, time.Minute
	case n.phase == "" || n.step == "":
		return n.phase + n.step, time.Minute
	}
	return n.phase + " · " + n.step, time.Minute
}

func (n *narrator) wait(text string) {
	n.mu.Lock()
	n.hold = text
	n.mu.Unlock()
}

// hear reads the same events the panel records.
func (n *narrator) hear(v Event) {
	var items []Event
	switch v.Str("type") {
	case "assistant":
		items = base.Items(obj(v["message"])["content"])
	case "item.started", "item.completed":
		items = []Event{obj(v["item"])}
	}
	for _, item := range items {
		phase, step := "", ""
		switch item.Str("type") {
		case "text", "agent_message":
			text, _ := splitHandoff(item.Str("text"))
			line, _, _ := strings.Cut(text, "\n")
			phase = approval.Line(line, 100)
		case "tool_use":
			step = toolStep(item.Str("name"), obj(item["input"]))
		case "command_execution":
			step = "rodando um comando"
		case "file_change":
			step = "editando arquivos"
		case "mcp_tool_call":
			step = toolStep("mcp__x__"+item.Str("tool"), nil)
		case "web_search":
			step = "pesquisando na web"
		}
		n.mu.Lock()
		if phase != "" {
			n.phase, n.step = phase, ""
		} else if step != "" {
			n.step = step
		}
		n.mu.Unlock()
	}
}

func toolStep(name string, in Event) string {
	if d := approval.Line(in.Str("description"), 70); d != "" {
		return d
	}
	file := approval.Line(path.Base(in.Str("file_path")+in.Str("notebook_path")), 50)
	switch name {
	case "Bash":
		return "rodando um comando"
	case "Read":
		return "lendo " + file
	case "Edit", "Write", "NotebookEdit":
		return "editando " + file
	case "Grep", "Glob", "LS", "ToolSearch":
		return "procurando"
	case "WebFetch", "WebSearch":
		return "pesquisando na web"
	case "Agent", "Task":
		return "usando um subagente"
	}
	if i := strings.LastIndex(name, "__"); i >= 0 {
		name = strings.ReplaceAll(name[i+2:], "_", " ")
	}
	return "usando " + approval.Line(name, 50)
}
