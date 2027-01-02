package listen

import (
	"context"
	"strings"

	"murilinho/internal/event"
	"murilinho/internal/slack"
)

// React adds a reaction to a message, or removes it when the name starts with -.
func React(ctx context.Context, api slack.Request, e Event, name string) error {
	if e.Str("channel") == event.SelfDM {
		return nil
	}
	op := "reactions.add"
	if strings.HasPrefix(name, "-") {
		op = "reactions.remove"
		name = strings.TrimPrefix(name, "-")
	}
	r, err := api(ctx, "bot_token", op, Event{"channel": e.Str("channel"), "timestamp": e.Str("ts"), "name": name})
	if r.Str("error") == "already_reacted" || r.Str("error") == "no_reaction" {
		return nil
	}
	return err
}
