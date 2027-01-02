// Package automation runs what the owner scheduled in the profile and keeps the
// computer awake while the controller lives.
package automation

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"murilinho/internal/event"
)

// File is optional. It lives only in the private profile
// and is never distributed. Commands are argv lists, executed without a shell.
const File = "automation.json"

type entry struct {
	Name       string   `json:"name"`
	Command    []string `json:"command"`
	Check      []string `json:"check"`
	Every      string   `json:"every"`
	Timeout    string   `json:"timeout"`
	RunAtStart bool     `json:"run_at_start"`
	OS         []string `json:"os"`
	every      time.Duration
	timeout    time.Duration
}

// Config is the file, already checked.
type Config struct {
	KeepAwake struct {
		Enabled bool                `json:"enabled"`
		Display bool                `json:"display"`
		Command map[string][]string `json:"command"`
	} `json:"keep_awake"`
	Schedules []entry `json:"schedules"`
}

var validName = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,39}$")
var systems = map[string]bool{"darwin": true, "linux": true, "windows": true}

func validArgv(argv []string) bool {
	if len(argv) == 0 || len(argv) > 64 || strings.TrimSpace(argv[0]) == "" {
		return false
	}
	for _, v := range argv {
		if strings.ContainsRune(v, 0) {
			return false
		}
	}
	return true
}

// Load reads the file. Without one there is nothing to run.
func Load(root string) (*Config, error) {
	path := filepath.Join(root, File)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// The file decides what the controller executes. Refuse links and files
	// that another account could rewrite.
	if !info.Mode().IsRegular() || info.Size() > 64<<10 || (runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0) {
		return nil, errors.New(File + " precisa ser um arquivo comum, pequeno e gravável só pelo dono")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parse(data)
}

func parse(data []byte) (*Config, error) {
	var a Config
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return nil, errors.New(File + " inválido: " + err.Error())
	}
	if len(a.Schedules) > 32 {
		return nil, errors.New("use até 32 agendamentos")
	}
	seen := map[string]bool{}
	for i := range a.Schedules {
		t := &a.Schedules[i]
		if !validName.MatchString(t.Name) || seen[t.Name] {
			return nil, fmt.Errorf("agendamento %d: nome ausente, inválido ou repetido", i+1)
		}
		seen[t.Name] = true
		if !validArgv(t.Command) || (t.Check != nil && !validArgv(t.Check)) {
			return nil, fmt.Errorf("agendamento %s: command e check são listas de argumentos", t.Name)
		}
		every, err := time.ParseDuration(t.Every)
		if err != nil || every < time.Minute {
			return nil, fmt.Errorf("agendamento %s: every precisa ser um intervalo de 1m ou mais, como 20m ou 6h", t.Name)
		}
		t.every, t.timeout = every, 10*time.Minute
		if t.Timeout != "" {
			limit, err := time.ParseDuration(t.Timeout)
			if err != nil || limit < time.Second || limit > 24*time.Hour {
				return nil, fmt.Errorf("agendamento %s: timeout entre 1s e 24h", t.Name)
			}
			t.timeout = limit
		}
		for _, goos := range t.OS {
			if !systems[goos] {
				return nil, fmt.Errorf("agendamento %s: os aceita darwin, linux e windows", t.Name)
			}
		}
	}
	for goos, argv := range a.KeepAwake.Command {
		if !systems[goos] || !validArgv(argv) {
			return nil, errors.New("keep_awake.command: use darwin, linux ou windows com uma lista de argumentos")
		}
	}
	return &a, nil
}

func (t entry) applies(goos string) bool {
	if len(t.OS) == 0 {
		return true
	}
	for _, v := range t.OS {
		if v == goos {
			return true
		}
	}
	return false
}

func powershellEncoded(script string) string {
	units := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(units))
	for i, v := range units {
		b[2*i], b[2*i+1] = byte(v), byte(v>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// Each default holds the system awake only while the controller process lives.
func keepAwakeCommand(goos string, pid int, display bool, override map[string][]string) ([]string, error) {
	id := strconv.Itoa(pid)
	if custom := override[goos]; len(custom) != 0 {
		argv := make([]string, len(custom))
		for i, v := range custom {
			argv[i] = strings.ReplaceAll(v, "{pid}", id)
		}
		return argv, nil
	}
	switch goos {
	case "darwin":
		argv := []string{"caffeinate", "-i", "-m", "-s"}
		if display {
			argv = append(argv, "-d")
		}
		return append(argv, "-w", id), nil
	case "linux":
		return []string{"systemd-inhibit", "--what=idle:sleep", "--who=" + event.BotName, "--why=Assistente em execução", "--mode=block", "tail", "--pid=" + id, "-f", "/dev/null"}, nil
	case "windows":
		// ES_CONTINUOUS | ES_SYSTEM_REQUIRED, plus ES_DISPLAY_REQUIRED on request.
		flags := "2147483649"
		if display {
			flags = "2147483651"
		}
		script := `$t = Add-Type -PassThru -Namespace Murilinho -Name Awake -MemberDefinition '[DllImport("kernel32.dll")] public static extern uint SetThreadExecutionState(uint flags);'; [void]$t::SetThreadExecutionState([uint32]` + flags + `); Wait-Process -Id ` + id
		return []string{"powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", powershellEncoded(script)}, nil
	}
	return nil, errors.New("sem padrão para este sistema, defina keep_awake.command")
}

// Log writes one line about an automation. Without text it writes nothing.
func Log(name, msg string) {
	if msg != "" {
		fmt.Fprintf(os.Stderr, "%s automação %s: %s\n", time.Now().Format(time.RFC3339), name, msg)
	}
}

// Never log arguments or output. Either may carry credentials.
func exitReason(err error) string {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "encerrou"
	case errors.Is(err, exec.ErrNotFound):
		return "comando não encontrado"
	case errors.As(err, &exit):
		return "código de saída " + strconv.Itoa(exit.ExitCode())
	}
	return "não foi possível executar"
}

func runArgv(ctx context.Context, dir string, argv []string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

func (t entry) execute(ctx context.Context, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	started := time.Now()
	// A passing check means the access is still valid and nothing has to run.
	if len(t.Check) != 0 && runArgv(ctx, dir, t.Check) == nil {
		return ""
	}
	err := runArgv(ctx, dir, t.Command)
	took := time.Since(started).Round(time.Second).String()
	switch {
	case err == nil:
		return "concluído em " + took
	case ctx.Err() == context.DeadlineExceeded:
		return "tempo esgotado após " + took
	case ctx.Err() != nil:
		return ""
	}
	return "falhou: " + exitReason(err)
}

func (t entry) loop(ctx context.Context, dir string) {
	wait := t.every
	if t.RunAtStart {
		wait = 0
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		Log(t.Name, t.execute(ctx, dir))
		wait = t.every
	}
}

func (a *Config) keepAwake(ctx context.Context) {
	argv, err := keepAwakeCommand(runtime.GOOS, os.Getpid(), a.KeepAwake.Display, a.KeepAwake.Command)
	if err != nil {
		Log("keep_awake", err.Error())
		return
	}
	quiet := false
	for ctx.Err() == nil {
		started := time.Now()
		err := exec.CommandContext(ctx, argv[0], argv[1:]...).Run()
		if ctx.Err() != nil {
			return
		}
		if !quiet {
			Log("keep_awake", "interrompido ("+exitReason(err)+"), nova tentativa a cada minuto")
		}
		quiet = time.Since(started) < time.Minute
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}

// Run blocks until ctx ends. A failing command never stops the controller.
func (a *Config) Run(ctx context.Context, root string) {
	dir, err := os.UserHomeDir()
	if err != nil {
		dir = root
	}
	var wg sync.WaitGroup
	if a.KeepAwake.Enabled {
		wg.Add(1)
		go func() { defer wg.Done(); a.keepAwake(ctx) }()
	}
	for _, t := range a.Schedules {
		if !t.applies(runtime.GOOS) {
			continue
		}
		wg.Add(1)
		go func(t entry) { defer wg.Done(); t.loop(ctx, dir) }(t)
	}
	wg.Wait()
}

// Status validates the file and prints a summary without arguments.
func Status(root string) error {
	a, err := Load(root)
	if err != nil {
		return err
	}
	if a == nil {
		fmt.Println("Sem " + File + " neste perfil.")
		return nil
	}
	state := "desligado"
	if a.KeepAwake.Enabled {
		state = "ligado"
		if argv, err := keepAwakeCommand(runtime.GOOS, os.Getpid(), a.KeepAwake.Display, a.KeepAwake.Command); err != nil {
			state += ", " + err.Error()
		} else if _, err = exec.LookPath(argv[0]); err != nil {
			state += ", comando não encontrado: " + filepath.Base(argv[0])
		}
	}
	fmt.Println("Manter acordado:", state)
	for _, t := range a.Schedules {
		note := ""
		if !t.applies(runtime.GOOS) {
			note = ", ignorado neste sistema"
		}
		if len(t.Check) != 0 {
			note += ", só executa se a verificação falhar"
		}
		if t.RunAtStart {
			note += ", executa ao iniciar"
		}
		fmt.Printf("%s: a cada %s, limite %s%s\n", t.Name, t.every, t.timeout, note)
	}
	fmt.Println("As mudanças valem no próximo início do controlador.")
	return nil
}
