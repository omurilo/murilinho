// Package engine runs Codex and Claude Code. It speaks the protocol of each one
// and hands every decision to who made the request. It knows nothing about
// Slack, the queue or the database.
package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"murilinho/internal/base"
)

// Event is a message from or to an engine.
type Event = base.Object

// Callbacks are serialized on the caller's goroutine. Only the framing of
// subprocess output happens asynchronously; provider stderr is never recorded.
type Request struct {
	Root, Motor, Model, Session, Prompt string
	ReadOnly                            bool
	Reader                              bool                       // delegated request: consult only, every action reaches the controller
	Builder                             bool                       // delegated request that may also change code; always with Reader
	Subagents                           string                     // model of the subagents, empty keeps the model of the request
	Agents                              string                     // definitions of the agents of the specialists, as JSON
	Refuse                              func(string, Event) string // why an action is out of the way of working, without ending the run
	Investigation                       bool                       // context-only background task, no tools or durable session
	Permission                          string
	Auto                                func(string, Event) bool // policy decision, before asking the owner
	Observe                             func(Event) error
	Approve                             func(string, Event) bool
	Denied                              func() string // why an action was not approved, when it was not a refusal
	Controls                            func() []Event
	Ack                                 func(string, string) error
	Messages                            []string                 // local tool server for Slack messages
	MessageWait                         time.Duration            // how long a call to it may take
	Shown                               func(string, Event) bool // whether the owner can see the action to decide it; without it, never
	ReadAgents                          []string                 // agents that never change files
	Held                                func() time.Duration     // time spent waiting for the owner
	Instructions, Effort                string                   // isolated calls only: system text and reasoning effort
}

type Error struct {
	Reason, Operation string
	RPCCode           int
	ResetAt           float64
}

func (e *Error) Error() string    { return e.Reason }
func Failure(reason string) error { return &Error{Reason: reason} }
func lowerJSON(x any) string      { b, _ := json.Marshal(x); return strings.ToLower(string(b)) }
func reasonOf(raw any) string {
	value := lowerJSON(raw)
	for _, group := range [][]string{
		{"thread_busy", "already has an active writer"},
		{"quota", "usagelimitexceeded", "usage_limit", "insufficient_quota", "rate_limit", "rate limit", "hit your limit", "hit your usage limit", "out of extra usage", "credit balance is too low"},
		{"context_limit", "contextwindowexceeded", "context_length_exceeded", "context window", "maximum context", "too many tokens"},
		{"provider_mismatch", "modelprovidermismatch", "provider mismatch"},
		{"model_unavailable", "modelnotfound", "model_not_found", "model does not exist", "unsupported model", "model is not supported", "not supported when using codex"},
		{"missing_thread", "thread not found", "threadnotfound", "no rollout found", "session not found", "unknown thread"},
		{"invalid_resume", "invalidresume", "failed to resume", "cannot resume", "invalid session", "failed to load rollout"},
		{"incomplete_tool_history", "tool_call_id", "tool_use_id", "no tool output", "missing tool result", "incomplete tool"},
		{"permission_denied", "permission denied", "permissiondenied", "forbidden", "approval denied"},
		{"authentication", "unauthorized", "authentication", "not logged in"},
		{"protocol", "invalid params", "invalidrequest", "invalid request", "invalidparams", "badrequest", "-32602", "-32600"},
	} {
		for _, marker := range group[1:] {
			if strings.Contains(value, marker) {
				return group[0]
			}
		}
	}
	return "provider_error"
}
func usageOf(raw any) map[string]int {
	obj := base.Map(raw)
	result := map[string]int{}
	for key, alt := range map[string]string{"input_tokens": "inputTokens", "cached_input_tokens": "cachedInputTokens", "output_tokens": "outputTokens"} {
		val := obj[key]
		if val == nil {
			val = obj[alt]
		}
		if key == "cached_input_tokens" && val == nil {
			val = obj["cache_read_input_tokens"]
		}
		result[key] = max(0, base.Number(val))
	}
	return result
}

type stream struct {
	ctx             context.Context
	request         Request
	events          <-chan Event
	write           func(Event) error
	session, answer string
	usage           map[string]int
	tracked         map[string]string
	refused         int
	tools           map[string]string
	deadline, beat  time.Time
	active          time.Time
	activeHeld      time.Duration
}

func (s *stream) observe(v Event) error {
	if s.request.Observe != nil {
		return s.request.Observe(v)
	}
	return nil
}
func (s *stream) mark(id, state string) error {
	if id == "" || s.request.Ack == nil {
		return Failure("protocol")
	}
	if err := s.request.Ack(id, state); err != nil {
		return Failure("control_ack_failed")
	}
	s.tracked[id] = state
	return nil
}
func (s *stream) controls() []Event {
	if s.request.Controls == nil || s.request.ReadOnly {
		return nil
	}
	return s.request.Controls()
}
func (s *stream) fail(raw any, op string) error {
	err := &Error{Reason: reasonOf(raw), Operation: op, RPCCode: base.Number(base.Map(raw)["code"])}
	if err.Reason == "quota" {
		err.ResetAt = resetOf(raw)
		if e := s.observe(Event{"type": "murilinho.quota", "reset_at": err.ResetAt}); e != nil {
			return e
		}
	}
	if err.Reason != "quota" {
		if e := s.observe(Event{"type": "murilinho.transport_error", "reason": err.Reason, "operation": op, "rpc_code": err.RPCCode}); e != nil {
			return e
		}
	}
	return err
}

func resetOf(raw any) float64 {
	var latest float64
	var visit func(any)
	visit = func(v any) {
		if list, ok := v.([]any); ok {
			for _, sub := range list {
				visit(sub)
			}
			return
		}
		for k, sub := range base.Map(v) {
			switch k {
			case "resets_at", "resetsAt", "reset_at", "reset_timestamp", "reset_time", "resetAt":
				ts := float64(base.Number(sub))
				if str, ok := sub.(string); ok {
					if date, e := time.Parse(time.RFC3339, str); e == nil {
						ts = float64(date.Unix())
					} else if value, e := strconv.ParseFloat(str, 64); e == nil {
						ts = value
					}
				}
				if ts > 1e12 {
					ts /= 1000
				}
				now := float64(time.Now().Unix())
				if ts > now && ts <= now+366*86400 {
					latest = max(latest, ts)
				}
			default:
				visit(sub)
			}
		}
	}
	visit(raw)
	return latest
}

// A request stops when the engine goes quiet, not because the work is long.
// The time waiting for the owner counts in neither limit.
const (
	quietLimit = 30 * time.Minute
	runLimit   = 3 * time.Hour
	ReasonTime = "time_limit"
)

func (s *stream) waited() time.Duration {
	if s.request.Held == nil {
		return 0
	}
	return s.request.Held()
}

func (s *stream) alive() { s.active, s.activeHeld = time.Now(), s.waited() }

func (s *stream) check() error {
	if s.ctx.Err() != nil {
		return Failure("interrupted")
	}
	held := s.waited()
	if now := time.Now(); now.After(s.deadline.Add(held)) || !s.active.IsZero() && now.After(s.active.Add(quietLimit+held-s.activeHeld)) {
		return Failure(ReasonTime)
	}
	if time.Since(s.beat) >= 3*time.Second {
		s.beat = time.Now()
		return s.observe(Event{"type": "murilinho.heartbeat"})
	}
	return nil
}
func (s *stream) read() (Event, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	select {
	case <-s.ctx.Done():
		return nil, Failure("interrupted")
	case ev, ok := <-s.events:
		if !ok {
			return nil, Failure("engine_closed")
		}
		s.alive()
		return ev, nil
	case <-time.After(100 * time.Millisecond):
		return nil, nil
	}
}
func (s *stream) execute() (err error) {
	if s.request.Investigation {
		if s.request.Session != "" {
			return Failure("invalid_resume")
		}
		s.request.ReadOnly = true
		s.request.Approve = nil
		s.request.Auto = nil
		s.request.Controls = nil
		s.request.Messages = nil
	}
	s.tracked = map[string]string{}
	s.beat = time.Now()
	s.deadline = s.beat.Add(runLimit)
	if s.request.Investigation {
		s.deadline = s.beat.Add(quietLimit)
	}
	s.alive()
	s.session = s.request.Session
	defer func() {
		for id, st := range s.tracked {
			if st == "accepted" || st == "sent" {
				if e := s.mark(id, "uncertain"); e != nil && err == nil {
					err = e
				}
			}
		}
		if e := s.observe(Event{"type": "murilinho.turn", "active": false}); e != nil && err == nil {
			err = e
		}
	}()
	switch s.request.Motor {
	case "codex":
		err = s.codex()
	case "claude":
		err = s.claude()
	default:
		return Failure("protocol")
	}
	if err == nil && (s.session == "" || strings.TrimSpace(s.answer) == "") {
		return Failure("protocol")
	}
	return err
}

func arguments(r Request) []string {
	if r.Investigation && r.Session != "" {
		return nil
	}
	switch r.Motor {
	case "codex":
		return []string{"codex", "app-server", "--stdio"}
	case "claude":
		args := []string{"claude", "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--replay-user-messages"}
		if r.Session != "" {
			args = append(args, "--resume", r.Session)
		}
		if r.Model != "" && modelID.MatchString(r.Model) {
			args = append(args, "--model", r.Model)
		}
		if r.Investigation {
			// Claude Code --help: an empty --tools list exposes no built-ins.
			// Restrict MCP independently, including built-in servers.
			args = append(args, "--tools", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`, "--disallowedTools", "mcp__*", "--no-chrome", "--disable-slash-commands", "--no-session-persistence", "--permission-mode", "dontAsk", "--permission-prompts", "none")
		} else if r.ReadOnly {
			args = append(args, "--no-chrome", "--permission-mode", "plan")
		} else if r.Approve != nil {
			if r.Reader {
				args = append(args, "--no-chrome")
			} else {
				args = append(args, "--chrome")
			}
			if len(r.Messages) > 0 {
				args = append(args, "--mcp-config", base.JSON(Event{"mcpServers": Event{MessageServer: Event{"type": "stdio", "command": r.Messages[0], "args": r.Messages[1:], "timeout": r.MessageWait.Milliseconds(), "alwaysLoad": true}}}))
			}
			if r.Agents != "" {
				args = append(args, "--agents", r.Agents)
			}
			args = append(args, "--permission-prompts", "host", "--permission-prompt-tool", "stdio", "--settings", claudeSettings)
		}
		return args
	}
	return nil
}

// environment sets the default of the subagents. A model the engine names for
// one subagent still wins.
func environment(r Request) []string {
	env := append(os.Environ(), "MURILINHO_ENGINE="+r.Motor)
	if r.Motor == "claude" && modelID.MatchString(r.Subagents) {
		env = append(env, "CLAUDE_CODE_SUBAGENT_MODEL="+r.Subagents)
	}
	return env
}

func readFrames(ctx context.Context, src io.Reader, out chan<- Event) {
	defer close(out)
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 65536), 8<<20)
	for scanner.Scan() {
		var ev Event
		if json.Unmarshal(scanner.Bytes(), &ev) != nil || ev == nil {
			continue
		}
		select {
		case out <- ev:
		case <-ctx.Done():
			return
		}
	}
}

func Run(ctx context.Context, r Request) (session, response string, usage map[string]int, err error) {
	args := arguments(r)
	if r.Investigation && r.Session != "" {
		return "", "", nil, Failure("invalid_resume")
	}
	return runCommand(ctx, r, args)
}

func runCommand(ctx context.Context, r Request, args []string) (session, response string, usage map[string]int, err error) {
	if len(args) == 0 || r.Root == "" || strings.TrimSpace(r.Prompt) == "" {
		return r.Session, "", nil, Failure("protocol")
	}
	if ctx.Err() != nil {
		return r.Session, "", nil, Failure("interrupted")
	}
	if err := Find(args[0]); err != nil {
		return r.Session, "", nil, err
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = Dir(r.Root)
	cmd.Env = environment(r)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, e := cmd.StdinPipe()
	if e != nil {
		return r.Session, "", nil, Failure("transport_error")
	}
	defer in.Close()
	out, e := cmd.StdoutPipe()
	if e != nil {
		return r.Session, "", nil, Failure("transport_error")
	}
	defer out.Close()
	if cmd.Start() != nil {
		return r.Session, "", nil, Failure("engine_start")
	}
	pid := cmd.Process.Pid
	marker := Marker(r.Root, pid)
	frameCtx, cancel := context.WithCancel(ctx)
	frames := make(chan Event, 256)
	go readFrames(frameCtx, out, frames)
	madeMarker := false
	defer func() {
		cancel()
		in.Close()
		stopped := make(chan struct{})
		go func() { _ = cmd.Wait(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				<-stopped
			}
		}
		if madeMarker {
			_ = os.Remove(marker)
		}
	}()
	f, e := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return r.Session, "", nil, Failure("transport_error")
	}
	madeMarker = true
	_, e = fmt.Fprint(f, pid)
	if f.Close() != nil || e != nil {
		return r.Session, "", nil, Failure("transport_error")
	}
	r.Root = cmd.Dir
	s := stream{ctx: ctx, request: r, events: frames}
	s.write = func(ev Event) error {
		if ctx.Err() != nil {
			return Failure("transport_error")
		}
		done := make(chan error, 1)
		go func() { done <- json.NewEncoder(in).Encode(ev) }()
		select {
		case e := <-done:
			if e == nil {
				return nil
			}
		case <-ctx.Done():
		case <-time.After(time.Minute):
		}
		return Failure("transport_error")
	}
	if e = s.observe(Event{"type": "murilinho.process", "pid": pid}); e != nil {
		return r.Session, "", nil, e
	}
	err = s.execute()
	if r.Investigation {
		s.session = ""
	}
	if err != nil {
		return s.session, "", s.usage, err
	}
	return s.session, s.answer, s.usage, nil
}

// Dir is where the engines run. Files stay below it so that their
// sandboxes can reach them.
func Dir(root string) string {
	if base.Exists(filepath.Join(root, "work")) && !base.Exists(filepath.Join(root, "engine.enabled")) {
		return filepath.Join(root, "work")
	}
	return root
}

// Marker names the file that exists while an engine runs.
func Marker(root string, pid int) string {
	return filepath.Join(root, fmt.Sprintf("engine.child.go-%d.of-%d.pid", pid, os.Getpid()))
}

// Names of the permission modes, as the owner chooses them.
const (
	ModeAsk   = "perguntar"
	ModeRisk  = "perigoso"
	ModeAdmin = "admin"
)

// MessageServer is the local tool server of the controller.
const MessageServer = "murilinho_slack"

// Ask rules take precedence over allow rules inherited from the user's own
// Claude settings, so every decision reaches the controller in every mode.
var claudeSettings = base.JSON(Event{"permissions": Event{"ask": []string{"Bash", "Read", "Edit", "Write", "NotebookEdit", "Glob", "Grep", "WebFetch", "WebSearch", "Skill", "Agent", "mcp__*"}}})
