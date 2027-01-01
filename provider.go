package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Callbacks are serialized on the caller's goroutine. Only the framing of
// subprocess output happens asynchronously; provider stderr is never recorded.
type ProviderRequest struct {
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
	Messages                            []string             // local tool server for Slack messages
	Held                                func() time.Duration // time spent waiting for the owner
	Instructions, Effort                string               // isolated calls only: system text and reasoning effort
}

type ProviderError struct {
	Reason, Operation string
	RPCCode           int
	ResetAt           float64
}

func (e *ProviderError) Error() string    { return e.Reason }
func providerFailure(reason string) error { return &ProviderError{Reason: reason} }
func providerObject(x any) Event {
	switch v := x.(type) {
	case Event:
		return v
	case map[string]any:
		return Event(v)
	}
	return nil
}
func providerJSON(x any) string { b, _ := json.Marshal(x); return strings.ToLower(string(b)) }
func providerReason(raw any) string {
	value := providerJSON(raw)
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
func providerNumber(x any) int {
	switch v := x.(type) {
	case int:
		return v
	case float64:
		if v == float64(int(v)) {
			return int(v)
		}
	case json.Number:
		n, _ := strconv.Atoi(string(v))
		return n
	}
	return 0
}
func providerUsage(raw any) map[string]int {
	obj := providerObject(raw)
	result := map[string]int{}
	for key, alt := range map[string]string{"input_tokens": "inputTokens", "cached_input_tokens": "cachedInputTokens", "output_tokens": "outputTokens"} {
		val := obj[key]
		if val == nil {
			val = obj[alt]
		}
		if key == "cached_input_tokens" && val == nil {
			val = obj["cache_read_input_tokens"]
		}
		result[key] = max(0, providerNumber(val))
	}
	return result
}

type providerStream struct {
	ctx             context.Context
	request         ProviderRequest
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

func (s *providerStream) observe(v Event) error {
	if s.request.Observe != nil {
		return s.request.Observe(v)
	}
	return nil
}
func (s *providerStream) mark(id, state string) error {
	if id == "" || s.request.Ack == nil {
		return providerFailure("protocol")
	}
	if err := s.request.Ack(id, state); err != nil {
		return providerFailure("control_ack_failed")
	}
	s.tracked[id] = state
	return nil
}
func (s *providerStream) controls() []Event {
	if s.request.Controls == nil || s.request.ReadOnly {
		return nil
	}
	return s.request.Controls()
}
func (s *providerStream) fail(raw any, op string) error {
	err := &ProviderError{Reason: providerReason(raw), Operation: op, RPCCode: providerNumber(providerObject(raw)["code"])}
	if err.Reason == "quota" {
		err.ResetAt = providerReset(raw)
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

func providerReset(raw any) float64 {
	var latest float64
	var visit func(any)
	visit = func(v any) {
		if list, ok := v.([]any); ok {
			for _, sub := range list {
				visit(sub)
			}
			return
		}
		for k, sub := range providerObject(v) {
			switch k {
			case "resets_at", "resetsAt", "reset_at", "reset_timestamp", "reset_time", "resetAt":
				ts := float64(providerNumber(sub))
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
	reasonTime = "time_limit"
)

func (s *providerStream) waited() time.Duration {
	if s.request.Held == nil {
		return 0
	}
	return s.request.Held()
}

func (s *providerStream) alive() { s.active, s.activeHeld = time.Now(), s.waited() }

func (s *providerStream) check() error {
	if s.ctx.Err() != nil {
		return providerFailure("interrupted")
	}
	held := s.waited()
	if now := time.Now(); now.After(s.deadline.Add(held)) || !s.active.IsZero() && now.After(s.active.Add(quietLimit+held-s.activeHeld)) {
		return providerFailure(reasonTime)
	}
	if time.Since(s.beat) >= 3*time.Second {
		s.beat = time.Now()
		return s.observe(Event{"type": "murilinho.heartbeat"})
	}
	return nil
}
func (s *providerStream) read() (Event, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	select {
	case <-s.ctx.Done():
		return nil, providerFailure("interrupted")
	case ev, ok := <-s.events:
		if !ok {
			return nil, providerFailure("engine_closed")
		}
		s.alive()
		return ev, nil
	case <-time.After(100 * time.Millisecond):
		return nil, nil
	}
}
func (s *providerStream) execute() (err error) {
	if s.request.Investigation {
		if s.request.Session != "" {
			return providerFailure("invalid_resume")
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
		return providerFailure("protocol")
	}
	if err == nil && (s.session == "" || strings.TrimSpace(s.answer) == "") {
		return providerFailure("protocol")
	}
	return err
}

func providerArgs(r ProviderRequest) []string {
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
				args = append(args, "--mcp-config", jsonText(Event{"mcpServers": Event{messageServer: Event{"type": "stdio", "command": r.Messages[0], "args": r.Messages[1:], "timeout": messageWait.Milliseconds(), "alwaysLoad": true}}}))
			}
			if r.Agents != "" {
				args = append(args, "--agents", r.Agents)
			}
			args = append(args, "--permission-prompts", "host", "--permission-prompt-tool", "stdio", "--settings", claudeAskSettings)
		}
		return args
	}
	return nil
}

// providerEnv sets the default of the subagents. A model the engine names for
// one subagent still wins.
func providerEnv(r ProviderRequest) []string {
	env := append(os.Environ(), "MURILINHO_ENGINE="+r.Motor)
	if r.Motor == "claude" && modelID.MatchString(r.Subagents) {
		env = append(env, "CLAUDE_CODE_SUBAGENT_MODEL="+r.Subagents)
	}
	return env
}

func readProviderFrames(ctx context.Context, src io.Reader, out chan<- Event) {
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

func runProvider(ctx context.Context, r ProviderRequest) (session, response string, usage map[string]int, err error) {
	args := providerArgs(r)
	if r.Investigation && r.Session != "" {
		return "", "", nil, providerFailure("invalid_resume")
	}
	return runProviderCommand(ctx, r, args)
}

func runProviderCommand(ctx context.Context, r ProviderRequest, args []string) (session, response string, usage map[string]int, err error) {
	if len(args) == 0 || r.Root == "" || strings.TrimSpace(r.Prompt) == "" {
		return r.Session, "", nil, providerFailure("protocol")
	}
	if ctx.Err() != nil {
		return r.Session, "", nil, providerFailure("interrupted")
	}
	if err := findEngine(args[0]); err != nil {
		return r.Session, "", nil, err
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = engineDir(r.Root)
	cmd.Env = providerEnv(r)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, e := cmd.StdinPipe()
	if e != nil {
		return r.Session, "", nil, providerFailure("transport_error")
	}
	defer in.Close()
	out, e := cmd.StdoutPipe()
	if e != nil {
		return r.Session, "", nil, providerFailure("transport_error")
	}
	defer out.Close()
	if cmd.Start() != nil {
		return r.Session, "", nil, providerFailure("engine_start")
	}
	pid := cmd.Process.Pid
	marker := childMarker(r.Root, pid)
	frameCtx, cancel := context.WithCancel(ctx)
	frames := make(chan Event, 256)
	go readProviderFrames(frameCtx, out, frames)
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
		return r.Session, "", nil, providerFailure("transport_error")
	}
	madeMarker = true
	_, e = fmt.Fprint(f, pid)
	if f.Close() != nil || e != nil {
		return r.Session, "", nil, providerFailure("transport_error")
	}
	r.Root = cmd.Dir
	s := providerStream{ctx: ctx, request: r, events: frames}
	s.write = func(ev Event) error {
		if ctx.Err() != nil {
			return providerFailure("transport_error")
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
		return providerFailure("transport_error")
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
