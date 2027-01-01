package app

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"

	"murilinho/internal/base"
)

// Negative means unavailable, zero means free, a positive value is a Unix reset.
// No conversation is opened, and no model is invoked for this query.
func codexReset(ctx context.Context, root string) float64 {
	return readCodexReset(ctx, root, []string{"codex", "app-server", "--stdio"})
}

func readCodexReset(ctx context.Context, root string, args []string) float64 {
	return quotaWindows(readLimits(ctx, root, args), unixNow())
}
func readLimits(ctx context.Context, root string, args []string) Event {
	if len(args) == 3 && args[0] == "claude" && args[1] == "-p" && args[2] == "/usage" {
		return directUsage(ctx, root)
	}
	var result Event
	if codexSession(ctx, root, args, func(c *codexTransport) (err error) {
		result, err = c.rpc("account/rateLimits/read", Event{})
		return err
	}) != nil {
		return nil
	}
	return result
}

// codexSession opens a short connection for account queries, without a thread.
func codexSession(ctx context.Context, root string, args []string, ask func(*codexTransport) error) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := findEngine(args[0]); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = root
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer output.Close()
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() { input.Close(); cancel(); _ = cmd.Wait() }()
	events := make(chan Event, 16)
	go readProviderFrames(ctx, output, events)
	s := providerStream{ctx: ctx, request: ProviderRequest{ReadOnly: true}, events: events, deadline: time.Now().Add(8 * time.Second), beat: time.Now(), write: func(e Event) error { return json.NewEncoder(input).Encode(e) }}
	client := codexTransport{providerStream: &s}
	if _, err = client.rpc("initialize", Event{"clientInfo": Event{"name": "murilinho-quota", "version": "1.0"}}); err != nil {
		return err
	}
	if err = s.write(Event{"method": "initialized", "params": Event{}}); err != nil {
		return err
	}
	return ask(&client)
}

func codexWindows(result Event) Event {
	selected := base.Map(base.Map(result["rateLimitsByLimitId"])["codex"])
	if len(selected) == 0 {
		selected = base.Map(result["rateLimits"])
	}
	return selected
}
func quotaWindows(result Event, now float64) float64 {
	selected := codexWindows(result)
	if len(selected) == 0 {
		return -1
	}
	var latest float64
	observed := false
	var visit func(any)
	visit = func(value any) {
		if list, ok := value.([]any); ok {
			for _, item := range list {
				visit(item)
			}
			return
		}
		obj := base.Map(value)
		if used, ok := obj["usedPercent"]; ok {
			switch used.(type) {
			case float64, int, json.Number:
				observed = true
				if providerNumber(used) >= 100 {
					when := float64(providerNumber(obj["resetsAt"]))
					if when > now {
						latest = max(latest, when)
					}
				}
			}
		}
		for _, item := range obj {
			visit(item)
		}
	}
	visit(selected)
	if latest > 0 {
		return latest
	}
	// Current app-server exposes the backend decision. A null or false
	// decision must not be inferred as recovery from the window alone.
	if allowed, present := result["ordinaryUsageAllowed"]; present {
		if allowed != true {
			return -1
		}
		return 0
	}
	if !observed {
		return -1
	}
	return 0
}
