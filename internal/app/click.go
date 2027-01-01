package app

import (
	"context"
	"fmt"
	"murilinho/internal/base"
	"os"
	"strings"
	"time"
)

// A click can meet a busy database. It is tried again for a while and, if it
// still cannot be recorded, whoever clicked is told.
var clickTimeout = 5 * time.Second

const clickAttempts = 4

// decisionButton reports whether a click belongs to approvalClick.
func decisionButton(p Event) bool {
	a := slackItems(p["actions"])
	return p.str("type") == "block_actions" && len(a) == 1 && (strings.HasPrefix(a[0].str("action_id"), "approval_") || a[0].str("action_id") == "run_continue")
}

// decide records a click outside the socket loop, so Slack gets its answer at
// once. It outlives the connection: Slack does not send the click again.
func (w *slackWatcher) decide(ctx context.Context, p Event) {
	ctx = context.WithoutCancel(ctx)
	w.clicks.Add(1)
	go func() {
		defer w.clicks.Done()
		if err := guarded(func() error { return w.recordClick(ctx, p) }); err != nil {
			fmt.Fprintf(os.Stderr, "%s clique em aprovação: %s\n", time.Now().Format(time.RFC3339), base.SafeText(err.Error(), 200))
		}
	}()
}

func (w *slackWatcher) recordClick(ctx context.Context, p Event) error {
	send := func(method string, body Event) error {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := w.api(ctx, "bot_token", method, body)
		return err
	}
	// Repeating is safe: a decision is only accepted while it is pending.
	for range clickAttempts {
		try, cancel := context.WithTimeout(ctx, clickTimeout)
		update := approvalClick(try, w.db, p)
		late := try.Err() != nil
		cancel()
		if update != nil {
			method := "chat.update"
			if !update.has("text") {
				method = "chat.delete"
			}
			return send(method, update)
		}
		if !late {
			return nil // not a valid decision, or already taken
		}
	}
	a, _ := slackButton(p)
	if a == nil {
		return nil
	}
	msg := slackMap(p["message"])
	thread := msg.str("thread_ts")
	if thread == "" {
		thread = msg.str("ts")
	}
	what := "#" + a.str("value")
	if a.str("action_id") == "run_continue" {
		what = "do pedido " + what
	} else {
		what = "da aprovação " + what
	}
	if err := send("chat.postMessage", Event{"channel": slackMap(p["channel"]).str("id"), "thread_ts": thread, "text": "⚠️ Não consegui registrar o clique " + what + ", porque o banco demorou a responder. Se os botões ainda estiverem na mensagem, clique de novo."}); err != nil {
		return fmt.Errorf("não registrado, e o aviso falhou: %w", err)
	}
	return fmt.Errorf("não registrado após %d tentativas", clickAttempts)
}
