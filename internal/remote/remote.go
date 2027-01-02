// Package remote opens the panel to a browser outside the machine: a tunnel, a
// password for each run and a gate that lets through only what the program
// allows. It never decides about a request: the panel still does.
package remote

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"syscall"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/store"
)

// Event is a JSON object, as the control socket carries it.
type Event = base.Object

// Access is the remote access of one profile.
type Access struct {
	Root string
	// Name is the bot, shown on the login page.
	Name func() string
	// Serves reports whether an address of the panel may be opened from outside.
	Serves func(method, path string) bool
	// Upload is the only address that receives a large body, with its limits.
	Upload     string
	UploadSize int64
	UploadTime time.Duration
	// Controller is the process that owns the panel. The tunnel ends with it.
	Controller func() (int, error)
}

var tunnelHost = regexp.MustCompile(`https://([a-z0-9-]+(?:\.z[0-9]+)?\.trycloudflare\.com)(?:[\s|/]|$)`)

// Address reports whether text is exactly the address of a tunnel.
func Address(text string) bool { return text != "" && tunnelHost.FindString(text) == text }

// Ask sends one request to the process that keeps the tunnel open. The answer
// to "access" holds the password: never store, log or send it to a model.
func Ask(root string, request Event) (Event, error) {
	conn, err := net.DialTimeout("unix", filepath.Join(root, "remote.sock"), time.Second)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	if err = json.NewEncoder(conn).Encode(request); err != nil {
		return nil, err
	}
	var result Event
	err = json.NewDecoder(io.LimitReader(conn, 8192)).Decode(&result)
	return result, err
}
func lockFile(root, key string) (*os.File, error) {
	fd, err := os.OpenFile(filepath.Join(root, key), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(fd.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fd.Close()
		return nil, err
	}
	return fd, nil
}
func control(conn net.Conn, g *gate, stop context.CancelFunc, start float64) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(time.Second))
	var e Event
	if json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&e) != nil {
		return
	}
	g.mu.Lock()
	host := g.host
	if !g.confirmedUntil.After(time.Now()) {
		host = ""
	}
	g.mu.Unlock()
	res := Event{"running": true, "ready": host != "", "pid": os.Getpid(), "started": start, "approval_verification": true}
	if host != "" {
		res["url"] = "https://" + host
	}
	switch e.Str("action") {
	case "verify":
		ok, _ := g.verify(e.Str("candidate"), true)
		res = Event{"verified": ok}
	case "access":
		if host != "" {
			res["password"] = g.pass
		}
	case "status":
	case "stop":
		res["running"] = false
		defer stop()
	default:
		return
	}
	_ = json.NewEncoder(conn).Encode(res)
}
func enabled(root string) bool {
	_, a := os.Stat(filepath.Join(root, "remote.enabled"))
	_, b := os.Stat(filepath.Join(root, "supervision.disabled"))
	return a == nil && os.IsNotExist(b)
}
func (a Access) serve(ctx context.Context) error {
	root := a.Root
	lock, err := lockFile(root, "remote.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if !enabled(root) {
		return errors.New("acesso remoto desativado")
	}
	port := 8765
	if db, err := store.OpenReadOnly(filepath.Join(root, "engine.sqlite3")); err == nil {
		var p int
		if db.QueryRow("SELECT value FROM config WHERE key='monitor_port'").Scan(&p) == nil && p > 0 && p <= 65535 {
			port = p
		}
		db.Close()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	parent, err := a.Controller()
	if err != nil {
		return errors.New("controlador indisponível")
	}
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if pid, err := a.Controller(); err != nil || pid != parent || !enabled(root) {
					cancel()
					return
				}
			}
		}
	}()
	g := &gate{site: a, pass: base.Random(), local: "http://127.0.0.1:" + strconv.Itoa(port), sessions: map[string]time.Time{}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	path := filepath.Join(root, "remote.sock")
	if s, e := os.Lstat(path); e == nil {
		if s.Mode()&os.ModeSocket == 0 {
			return errors.New("caminho de controle ocupado")
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	ctl, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer ctl.Close()
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	pid := filepath.Join(root, "remote.pid")
	if err = os.WriteFile(pid, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		return err
	}
	defer os.Remove(pid)
	start := store.Now()
	go func() {
		for {
			conn, err := ctl.Accept()
			if err != nil {
				cancel()
				return
			}
			go control(conn, g, cancel, start)
		}
	}()
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 75 * time.Second, IdleTimeout: 60 * time.Second}
	defer srv.Close()
	go func() { _ = srv.Serve(l); cancel() }()
	go g.monitorLogin(ctx)
	target := "http://" + l.Addr().String()
	cmd := exec.Command("npx", "--yes", "cf@latest", "tunnels", "quick-start", target)
	if cloud, err := exec.LookPath("cloudflared"); err == nil {
		cmd = exec.Command(cloud, "tunnel", "--url", target)
	}
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err = cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(pipe)
		for sc.Scan() {
			if m := tunnelHost.FindStringSubmatch(sc.Text()); m != nil {
				g.mu.Lock()
				if g.host == "" {
					g.host = m[1]
				}
				g.mu.Unlock()
			}
		}
		if sc.Err() != nil {
			cancel()
		}
		done <- cmd.Wait()
	}()
	select {
	case err = <-done:
		return err
	case <-ctx.Done():
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
	return nil
}

// Command runs start, stop, status, access or serve, which is the process that
// keeps the tunnel open.
func (a Access) Command(ctx context.Context, action string) error {
	root := a.Root
	mark := filepath.Join(root, "remote.enabled")
	if action == "serve" {
		return a.serve(ctx)
	}
	if !base.In(action, "start", "start-quiet", "stop", "stop-keep", "status", "access") {
		return errors.New("use start, stop, status ou access")
	}
	if action == "stop" || action == "stop-keep" {
		if action == "stop" {
			if err := os.Remove(mark); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if _, err := Ask(root, Event{"action": "stop"}); err != nil && !os.IsNotExist(err) {
			return err
		}
		for i := 0; i < 80; i++ {
			if _, err := os.Stat(filepath.Join(root, "remote.sock")); os.IsNotExist(err) {
				return nil
			}
			time.Sleep(100 * time.Millisecond)
		}
		return errors.New("túnel ainda está encerrando")
	}
	if action == "start" || action == "start-quiet" {
		if _, err := a.Controller(); err != nil {
			return errors.New("controlador indisponível")
		}
		lock, err := lockFile(root, "remote.start.lock")
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = os.WriteFile(mark, nil, 0600); err != nil {
			return err
		}
		if !enabled(root) {
			return errors.New("supervisão desativada")
		}
		if _, err = Ask(root, Event{"action": "status"}); err != nil {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			cmd := exec.Command(exe, "remoto", "serve")
			cmd.Dir = root
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err = cmd.Start(); err != nil {
				return err
			}
			_ = cmd.Process.Release()
		}
		for i := 0; i < 225; i++ {
			r, _ := Ask(root, Event{"action": "status"})
			if r["ready"] == true {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
		}
		status, _ := Ask(root, Event{"action": "status"})
		if !status.Has("ready") {
			return errors.New("acesso externo não confirmado")
		}
		if action == "start-quiet" {
			return nil
		}
		action = "status"
	}
	if action == "access" {
		fi, err := os.Stdout.Stat()
		if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
			return errors.New("acesse a senha somente no terminal local")
		}
	}
	r, err := Ask(root, Event{"action": action})
	if err != nil {
		fmt.Println("off  túnel do painel")
		return nil
	}
	if r["ready"] != true {
		fmt.Println("on   túnel iniciando")
		return nil
	}
	fmt.Println("on   painel remoto: " + r.Str("url"))
	if action == "access" {
		fmt.Println("senha desta execução: " + r.Str("password"))
	}
	return nil
}
