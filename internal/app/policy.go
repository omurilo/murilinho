package app

import (
	"context"
	"os"
	"strings"
	"sync"

	"murilinho/internal/access"
	"murilinho/internal/approval"
	"murilinho/internal/attachment"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/message"
	"murilinho/internal/rules"
	"murilinho/internal/slack"
	"murilinho/internal/works"
)

// role is who a request acts for and what the engine may receive. It is set
// once per attempt. policy_test.go freezes the result of every combination.
type role struct {
	guest    bool // not the owner
	peer     bool // second opinion about an answer of the other engine
	tests    bool // second opinion that may also run tests, each one approved
	reader   bool // delegated: consults with tools, never with the owner's mode
	build    bool // delegated: also changes code, within rules.HeldForGuest
	readOnly bool // no decision ever reaches the controller
	isolated bool // context only, without tools
}

// files reports whether the request exchanges files with its own folder.
func (w role) files() bool { return !w.readOnly && (!w.reader || w.build) }

func peerEvent(e Event) bool {
	return event.FromOwner(e) && e.Str("channel") == event.BotDM && e.Has("_peer")
}

func (r Runtime) roleOf(j Job, e Event, mode string) role {
	w := role{guest: !event.FromOwner(e) && !event.OwnerPresent(e), peer: peerEvent(e)}
	w.reader = w.guest && !j.Background && mode != "reconcile" && j.Reason == "" && access.Delegated(r.DB, e)
	w.build = w.reader && access.Builds(r.DB, e)
	w.isolated = w.peer || j.Background || w.guest && !w.reader
	w.readOnly = w.isolated || mode == "reconcile" || j.Reason == "legacy_unverified"
	return w
}

// permit hands the engine what the role allows. It returns the function that
// ends the message tool.
func (a *attempt) permit(ctx context.Context, stopTurn context.CancelFunc, req *engine.Request) func() {
	req.ReadOnly, req.Investigation, req.Reader, req.Builder = a.role.readOnly, a.role.isolated, a.role.reader, a.role.build
	switch {
	case a.role.tests:
		a.permitTests(ctx, req)
	case a.role.reader:
		a.permitReader(ctx, req)
		if a.works != nil {
			return a.serveTools(ctx, req, message.Messenger{OnlyWork: true}, func(context.Context, Event) bool { return false })
		}
	case !a.role.readOnly:
		return a.permitOwner(ctx, stopTurn, req)
	}
	return func() {}
}

// approve asks a person and waits for the answer.
func (a *attempt) approve(ctx context.Context, method string, p Event) bool {
	return a.r.waiting(ctx, a.e, a.j.ID, a.voice, func() bool { return approval.Ask(ctx, a.r.DB, a.j.ID, a.run, method, p) })
}

func (a *attempt) permitTests(ctx context.Context, req *engine.Request) {
	req.Reader, req.ReadOnly, req.Investigation, req.Permission = true, false, false, engine.ModeAsk
	req.Prompt += "\nREVISÃO COM TESTES. Inspecione o diff do pedido indicado e rode testes relevantes após aprovação. Não altere o código nem faça operações externas. Não repita o pedido original. Se não localizar o código, peça o caminho."
	var asking sync.Mutex
	req.Approve = func(method string, p Event) bool {
		asking.Lock()
		defer asking.Unlock()
		if method != engine.CodexCommand && (method != engine.ClaudeTool || !base.In(p.Str("tool_name"), "Bash", "Read", "Grep", "Glob")) {
			return false
		}
		if p.Has("additionalPermissions") || obj(p["input"]).Has("dangerouslyDisableSandbox") || obj(p["input"]).Has("run_in_background") {
			return false
		}
		if a.gate.Check(ctx, method, p) == gate.Danger || a.gate.Danger {
			return false
		}
		return a.approve(ctx, method, p)
	}
}

// permitReader serves another person. The owner's mode never applies. Access is
// read again on every action, so taking it away stops a request that is running.
func (a *attempt) permitReader(ctx context.Context, req *engine.Request) {
	r, e, job := a.r, a.e, a.j.ID
	req.Permission = engine.ModeAsk
	req.Auto = func(method string, p Event) bool {
		if !access.Delegated(r.DB, e) {
			return false
		}
		if name, ok := strings.CutPrefix(p.Str("tool_name"), "mcp__"+message.Server+"__"); ok && method == engine.ClaudeTool {
			return works.IsTool(name)
		}
		if rules.Private(r.Root, job, method, p) {
			p["_private"] = true
		} else {
			// Connectors read the owner's accounts, so those go to the owner.
			if !strings.HasPrefix(p.Str("tool_name"), "mcp__") && gate.KnownRead(r.DB, r.Root, engine.ModeRisk, method, p) {
				return true
			}
			// The owner released this whole request by button.
			if approval.RunCovers(r.DB, a.run, method, p) {
				return a.gate.Decide(ctx, engine.ModeRisk, method, p, true)
			}
			if a.role.build && access.Builds(r.DB, e) && gate.Mode(r.DB) != engine.ModeAsk {
				if attachment.OutboxWrite(r.Root, job, method, p) {
					return true
				}
				if len(rules.HeldForGuest(r.Root, job, method, p)) == 0 {
					return a.gate.DecideTalk(ctx, method, p, false)
				}
			}
		}
		// Otherwise the gate only stops attacks. It never approves.
		a.gate.Check(ctx, method, p)
		return false
	}
	req.Approve = func(method string, p Event) bool {
		if a.role.build && access.Builds(r.DB, e) {
			p["_held"] = a.gate.Why(method, p, rules.HeldForGuest(r.Root, job, method, p))
		}
		return !a.gate.Danger && access.Delegated(r.DB, e) && a.approve(ctx, method, p)
	}
}

// ownerAuto decides, without asking, an action of the owner's own request. The
// mode is read on every action, so tightening it affects running requests.
func (a *attempt) ownerAuto(ctx context.Context, method string, p Event) bool {
	r, j := a.r, a.j
	mode := gate.Mode(r.DB)
	other := event.OwnerPresent(a.e)
	if (j.Consult || other) && mode == engine.ModeAdmin {
		// A wrong reading of the message must not change anything: neither the
		// admin mode nor a released conversation counts. The same goes for the
		// words of another person, even with the owner watching.
		mode = engine.ModeRisk
	}
	if other && !message.IsTool(method, p.Str("tool_name")) {
		// The answer goes to that person: the owner decides on private data and
		// on connectors, which read the owner's accounts.
		if rules.Private(r.Root, j.ID, method, p) {
			p["_private"] = true
			a.gate.Check(ctx, method, p)
			return false
		}
		if strings.HasPrefix(p.Str("tool_name"), "mcp__") {
			return false
		}
	}
	if message.IsTool(method, p.Str("tool_name")) || gate.KnownRead(r.DB, r.Root, mode, method, p) || mode == engine.ModeRisk && attachment.OutboxWrite(r.Root, j.ID, method, p) {
		return true
	}
	released := approval.RunCovers(r.DB, a.run, method, p)
	if !j.Consult && !released && mode == engine.ModeRisk && gate.TalkUntil(r.DB, j.Conversation) > 0 {
		return a.gate.DecideReleased(ctx, j.Events, j.Conversation, method, p, rules.Held(r.Root, method, p), gate.ClusterReleased(r.DB, j.Conversation))
	}
	return a.gate.Decide(ctx, mode, method, p, released)
}

func (a *attempt) permitOwner(ctx context.Context, stopTurn context.CancelFunc, req *engine.Request) func() {
	r, j := a.r, a.j
	req.Permission = gate.Mode(r.DB)
	if event.OwnerPresent(a.e) && req.Permission == engine.ModeAdmin {
		// In the admin mode Codex does not send every action to the controller.
		req.Permission = engine.ModeRisk
	}
	req.Auto = func(method string, p Event) bool { return a.ownerAuto(ctx, method, p) }
	// A new proposal replaces the previous one, so ask one at a time.
	var asking sync.Mutex
	ask := func(ctx context.Context, method string, p Event) bool {
		asking.Lock()
		defer asking.Unlock()
		return a.approve(ctx, method, p)
	}
	req.Approve = func(method string, p Event) bool {
		if a.gate.Danger {
			return false
		}
		if j.Consult {
			return ask(ctx, method, p)
		}
		if gate.Mode(r.DB) == engine.ModeRisk && gate.TalkUntil(r.DB, j.Conversation) > 0 {
			p["_held"] = a.gate.Why(method, p, rules.Held(r.Root, method, p))
		}
		ctx, stop := context.WithCancel(ctx)
		defer stop()
		go r.follow(ctx, j, a.run, func() bool {
			return gate.Mode(r.DB) == engine.ModeRisk && gate.TalkCovers(r.DB, r.Root, j.Conversation, method, p) && a.gate.Passed(method, p, gate.ClusterReleased(r.DB, j.Conversation))
		})
		return ask(ctx, method, p)
	}
	req.Controls = func() []Event { return controls(r.DB, j.ID) }
	req.Ack = func(id, state string) error { return a.ack(id, state) }
	pause := &message.Pause{}
	req.Held = pause.Sum
	m := message.Messenger{Stop: stopTurn, Consult: j.Consult || event.OwnerPresent(a.e)}
	return a.serveTools(ctx, req, m, func(ctx context.Context, p Event) bool {
		return pause.While(func() bool { return ask(ctx, approval.MessageMethod, p) })
	})
}

// serveTools starts the controller's side of the local tool server.
func (a *attempt) serveTools(ctx context.Context, req *engine.Request, m message.Messenger, approve func(context.Context, Event) bool) func() {
	r := a.r
	bin, err := os.Executable()
	if err != nil {
		return func() {}
	}
	req.Messages, req.MessageWait = message.Command(bin, r.Root, a.run, m.OnlyWork), message.Wait
	m.DB, m.API, m.Root, m.Job, m.Run, m.Origin, m.Works = r.DB, (slack.Client{Root: r.Root}).Do, r.Root, a.j.ID, a.run, a.e, a.works
	serving, stop := context.WithCancel(ctx)
	m.Approve = func(p Event) bool { return approve(serving, p) }
	served := make(chan struct{})
	go func() { defer close(served); m.Serve(serving) }()
	return func() { stop(); <-served }
}
