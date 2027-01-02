package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"murilinho/internal/base"
)

// CodexFallback is the model while the list was never read.
const CodexFallback = "gpt-6.2-sol"

var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\[\]-]{0,99}$`)

// Model is a model as the engine lists it.
type Model struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
}

// ListModels asks the engine itself, without opening a conversation.
func ListModels(ctx context.Context, motor string) ([]Model, error) {
	var out []Model
	var err error
	switch motor {
	case "codex":
		out, err = codexModels(ctx, []string{"codex", "app-server", "--stdio"})
	case "claude":
		out, err = claudeModels(ctx, []string{"claude", "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--no-session-persistence", "--restricted", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`})
	default:
		return nil, errors.New("motor desconhecido")
	}
	if err == nil && len(out) == 0 {
		err = errors.New("lista de modelos vazia")
	}
	return out, err
}

func codexModels(ctx context.Context, args []string) ([]Model, error) {
	var out []Model
	err := codexSession(ctx, os.TempDir(), args, func(c *codexTransport) error {
		cursor := any(nil)
		for range 10 {
			page, err := c.rpc("model/list", Event{"cursor": cursor})
			if err != nil {
				return err
			}
			for _, m := range base.Items(page["data"]) {
				id := m.Str("model")
				if id == "" {
					id = m.Str("id")
				}
				if m["hidden"] != true {
					out = addModel(out, id, m.Str("displayName"), m.Str("description"))
				}
			}
			if page.Str("nextCursor") == "" {
				return nil
			}
			cursor = page["nextCursor"]
		}
		return nil
	})
	return out, err
}

func addModel(list []Model, id, name, detail string) []Model {
	if !modelID.MatchString(id) {
		return list
	}
	if name == "" {
		name = id
	}
	return append(list, Model{id, base.SafeText(name, 60), base.SafeText(detail, 120)})
}

// claudeModels asks only for the session description. No message is sent.
func claudeModels(ctx context.Context, args []string) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := Find(args[0]); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = os.TempDir()
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	defer func() { in.Close(); cancel(); _ = cmd.Wait() }()
	events := make(chan Event, 16)
	go readFrames(ctx, pipe, events)
	if err = json.NewEncoder(in).Encode(Event{"type": "control_request", "request_id": "models", "request": Event{"subtype": "initialize"}}); err != nil {
		return nil, err
	}
	for ev := range events {
		reply := base.Map(ev["response"])
		if ev.Str("type") != "control_response" || reply.Str("request_id") != "models" {
			continue
		}
		var out []Model
		for _, m := range base.Items(base.Map(reply["response"])["models"]) {
			// "default" repeats another entry. Leaving the choice empty means it.
			if m.Str("value") != "default" {
				out = addModel(out, m.Str("value"), m.Str("displayName"), m.Str("description"))
			}
		}
		return out, nil
	}
	return nil, errors.New("o motor não informou os modelos")
}

// FindModel accepts the exact id or a part of the name, such as opus or
// gpt-6.1-sol. The engines list the newest first, so the first match wins.
func FindModel(list []Model, name string) (Model, bool) {
	plain := func(s string) string {
		return strings.Trim(strings.Map(func(r rune) rune {
			if strings.ContainsRune(" ._", r) {
				return '-'
			}
			return r
		}, strings.ToLower(s)), "-")
	}
	want := plain(name)
	for _, m := range list {
		if plain(m.ID) == want || plain(m.Name) == want {
			return m, true
		}
	}
	if len(want) >= 3 {
		for _, m := range list {
			if strings.Contains("-"+plain(m.ID)+"-", "-"+want+"-") || strings.Contains("-"+plain(m.Name)+"-", "-"+want+"-") {
				return m, true
			}
		}
	}
	return Model{}, false
}
