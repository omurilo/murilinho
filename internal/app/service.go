package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/attachment"
	"murilinho/internal/automation"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/escuta"
	"murilinho/internal/event"
	"murilinho/internal/history"
	"murilinho/internal/listen"
	"murilinho/internal/models"
	"murilinho/internal/panel"
	"murilinho/internal/reminder"
	"murilinho/internal/slack"
	"murilinho/internal/store"
	"murilinho/internal/upgrade"
)

func recoverJobs(db *sql.DB) error {
	return store.Tx(db, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE jobs SET status='ready',response='Comando de túnel interrompido. Confira com túnel status antes de tentar de novo.' WHERE status='local_tunnel'"); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE review_notifications SET status='uncertain' WHERE status='sending'"); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE jobs SET status='pending' WHERE status='held_upgrade'"); err != nil {
			return err
		}
		// Requests with an owner belong to the previous version. See reapRetired.
		return interruptJobs(tx, "id NOT IN (SELECT job_id FROM job_owners)")
	})
}

// interruptJobs closes the runs of the matching requests. Any missing receipt
// or possible side effect must survive a restart for review.
func interruptJobs(tx *sql.Tx, match string) error {
	match = "(SELECT id FROM jobs WHERE status='running' AND " + match + ")"
	rows, err := store.Rows(tx, "SELECT job_id FROM live_turns WHERE job_id IN "+match+" OR job_id NOT IN (SELECT id FROM jobs WHERE status='running')")
	if err != nil {
		return err
	}
	for _, v := range rows {
		if err = finishControls(tx, store.Int(v["job_id"]), false); err != nil {
			return err
		}
	}
	now := store.Now()
	if _, err = tx.Exec("UPDATE job_runs SET finished=?,stage='Execução interrompida' WHERE finished IS NULL AND (job_id IN "+match+" OR job_id NOT IN (SELECT id FROM jobs WHERE status='running'))", now); err != nil {
		return err
	}
	rows, err = store.Rows(tx, "SELECT id,event FROM jobs WHERE id IN "+match)
	if err != nil {
		return err
	}
	for _, v := range rows {
		id := store.Int(v["id"])
		e := base.Parse(v.Str("event"))
		if _, err = tx.Exec("UPDATE jobs SET status='needs_review',error='restart_resume',updated=? WHERE id=?", now, id); err != nil {
			return err
		}
		if err = notifyReview(tx, Job{ID: id, Events: []Event{e}}, "restart_resume"); err != nil {
			return err
		}
	}
	return nil
}

func (r Runtime) intake() error {
	f, err := os.OpenFile(filepath.Join(r.Root, "events.log"), os.O_CREATE|os.O_RDONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	return store.Tx(r.DB, func(tx *sql.Tx) error {
		if err := event.RefreshWork(tx); err != nil {
			return err
		}
		if err := ingest(tx, f, time.Now()); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('heartbeat',?)", store.Now()); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE jobs SET status='done',updated=? WHERE status='steering_wait' AND id IN (SELECT m.source_job_id FROM steering_messages m JOIN jobs p ON p.id=m.job_id WHERE m.state='answered' AND p.status='done')", store.Now()); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE jobs SET status=(SELECT status FROM jobs p WHERE p.id=jobs.parent_id) WHERE status='batched' AND EXISTS(SELECT 1 FROM jobs p WHERE p.id=jobs.parent_id AND p.status IN ('done','failed','needs_review','uncertain','delivery_uncertain'))"); err != nil {
			return err
		}
		expired, err := store.Rows(tx, "SELECT id,job_id FROM task_authorizations WHERE status IN ('pending','granted') AND expires_at<=?", store.Now())
		if err != nil {
			return err
		}
		for _, a := range expired {
			if _, err = tx.Exec("UPDATE task_authorizations SET status='expired' WHERE id=?", a["id"]); err != nil {
				return err
			}
			if err = approval.Audit(tx, store.Int(a["job_id"]), store.Int(a["id"]), "expire", "controller"); err != nil {
				return err
			}
		}
		return nil
	})
}
func (r Runtime) deliver(ctx context.Context, s slack.Client) error {
	var post slack.Post
	ok, err := deliverOne(ctx, r.DB, func(ctx context.Context, p slack.Post) (slack.Receipt, error) { post = p; return s.Send(ctx, p) }, time.Now)
	if err != nil || !ok {
		return err
	}
	var state, outcome, raw, reply string
	err = r.DB.QueryRow("SELECT j.status,coalesce(o.outcome,''),coalesce(j.input_events,json_array(json(j.event))),j.response FROM jobs j LEFT JOIN review_outcomes o ON o.job_id=j.id WHERE j.id=?", post.Job).Scan(&state, &outcome, &raw, &reply)
	if err != nil {
		return err
	}
	if state == "done" {
		var events []Event
		if json.Unmarshal([]byte(raw), &events) == nil {
			for _, e := range events {
				r.mark(ctx, s, e, outcome == "blocked" || outcome == "needs_review" || legacyRefusal.MatchString(reply))
			}
		}
	}
	return nil
}
func (r Runtime) serve(ctx context.Context, watch bool) error {
	return r.serveUntil(ctx, watch, make(chan *upgrade.Replacement), r.updater().Activate)
}

func (r Runtime) serveUntil(ctx context.Context, watch bool, updates chan *upgrade.Replacement, activate func(*upgrade.Replacement) error) error {
	lock, err := acquireConsumer(r.Root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = initDB(r.DB); err != nil {
		return err
	}
	var port int
	if err = r.DB.QueryRow("SELECT coalesce((SELECT value FROM config WHERE key='monitor_port'),8765)").Scan(&port); err != nil {
		return err
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	defer l.Close()
	port = l.Addr().(*net.TCPAddr).Port
	if _, err = r.DB.Exec("INSERT OR REPLACE INTO config VALUES('monitor_port',?)", port); err != nil {
		return err
	}
	if err = recoverOutbox(r.DB, time.Now()); err != nil {
		return err
	}
	if err = recoverJobs(r.DB); err != nil {
		return err
	}
	pid := filepath.Join(r.Root, "go-engine.pid")
	pf, err := os.OpenFile(pid, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer pf.Close()
	if err = syscall.Flock(int(pf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	if err = pf.Truncate(0); err != nil {
		return err
	}
	if _, err = pf.WriteString(strconv.Itoa(os.Getpid())); err != nil {
		return err
	}
	handed := false // the pid file and the tunnel already belong to the next version
	defer func() {
		if !handed {
			os.Remove(pid)
		}
	}()
	defer func() {
		if !handed && base.Exists(filepath.Join(r.Root, "remote.enabled")) {
			_ = remoteAccess(r.Root).Command(context.Background(), "stop")
		}
	}()
	// Closed last: a request that is ending may still read its conversation.
	talk, closeTalk := r.openRoom()
	defer closeTalk()
	ctx, cancel := context.WithCancel(ctx)
	// The front is what only one controller may do: Slack, panel, queue and
	// delivery. It stops on a handover while running requests keep ctx.
	front, stopFront := context.WithCancel(ctx)
	var wg, frontWG sync.WaitGroup
	defer func() { cancel(); stopFront(); frontWG.Wait(); wg.Wait() }()
	drain := make(chan struct{})
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	defer signal.Stop(signals)
	routine := func(name string, delay time.Duration, fn func() error) {
		frontWG.Add(1)
		go func() { defer frontWG.Done(); r.keep(front, name, delay, fn) }()
	}
	s := slack.Client{Root: r.Root}
	page := panelProgram(r.Root)
	page.Room, page.Click = talk, r.roomClick
	if _, err := keepCredentials(r.Root); err != nil {
		fmt.Fprintf(os.Stderr, "%s pasta de credenciais: %s\n", time.Now().Format(time.RFC3339), base.SafeText(err.Error(), 200))
	}
	door := l
	routine("painel", time.Second, func() error {
		if door == nil {
			again, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				return err
			}
			door = again
		}
		on := door
		door = nil
		defer on.Close()
		return panel.Serve(front, page, r.Root, r.DB, on)
	})
	routine("fila", 500*time.Millisecond, r.intake)
	routine("lembretes", 5*time.Second, func() error { return reminder.Fire(front, r.DB, time.Now(), models.Topic) })
	routine("tunel", 400*time.Millisecond, func() error { return r.handleTunnel(ctx, controlTunnel) })
	routine("cota", time.Second, func() error { return r.completeQuota(ctx, engine.ReadLimits) })
	routine("modelos", time.Second, func() error { return models.Complete(ctx, r.DB, steerModelChange, engine.ListModels) })
	routine("entrega", 350*time.Millisecond, func() error { return r.deliver(ctx, s) })
	if _, err = r.DB.Exec("UPDATE job_files SET status='uncertain' WHERE status='sending'"); err != nil {
		return err
	}
	routine("arquivos", time.Second, func() error { return attachment.Send(ctx, r.DB, s.Do) })
	routine("limpeza", 6*time.Hour, func() error { return attachment.Clean(r.DB, r.Root, time.Now()) })
	routine("backup", 10*time.Minute, func() error { return store.Upkeep(front, r.DB, time.Now()) })
	routine("avisos", time.Second, func() error { return r.notify(ctx, s) })
	routine("paralelo", time.Second, func() error { return r.offer(ctx, s.Call) })
	routine("espera", 20*time.Second, func() error { return r.showWaits(front, s.Call, store.Now()) })
	routine("prazos", 2*time.Second, func() error { return r.lapse(ctx, s.Do) })
	routine("aprovacoes", time.Second, func() error { return r.settle(ctx, s.Do) })
	routine("versao-anterior", 2*time.Second, r.reapRetired)
	if watch {
		if !event.PanelOnly() {
			routine("slack", time.Second, func() error { return listen.Run(front, s, r.DB, &slackApp{root: r.Root, db: r.DB, api: s.Do}) })
			routine("conversas", 15*time.Second, func() error { return r.checkConversation(front, s.Do) })
		}
		routine("prs", 10*time.Second, func() error { return r.checkPR(front, readPR) })
		if runtime.GOOS == "linux" && upgrade.Kind(r.Root) == "local" {
			routine("escuta", time.Second, func() error {
				if err := escuta.Refresh(front); err != nil {
					automation.Log("escuta", err.Error())
				}
				return errRoutineDone
			})
		}
		if escuta.Bundled() && upgrade.Kind(r.Root) == "local" {
			routine("escuta", time.Second, func() error {
				if err := escuta.InstallMac(front); err != nil {
					automation.Log("escuta", err.Error())
				}
				return errRoutineDone
			})
		}
		routine("atualizacoes", time.Second, func() error { r.updater().Watch(front, updates); return errRoutineDone })
		// Optional: a bad file or command must not stop the service.
		if auto, err := automation.Load(r.Root); err != nil {
			automation.Log("config", "ignorada, "+err.Error())
		} else if auto != nil {
			routine("automacao", time.Minute, func() error { auto.Run(front, r.Root); return errRoutineDone })
		}
	}
	dispatcher := Dispatcher{DB: r.DB, Clock: time.Now, Foreground: r.perform, Investigation: r.perform, Settled: make(chan struct{})}
	finished := make(chan error, 1)
	wg.Add(1)
	go func() { defer wg.Done(); finished <- dispatcher.Serve(ctx, drain) }()
	select {
	case u := <-updates:
		close(drain)
		select {
		case <-dispatcher.Settled:
		case err := <-finished:
			finished <- err
		}
		if len(finished) == 0 && u.Handover && ctx.Err() == nil {
			if mark, err := retire(r.Root, r.DB); err == nil {
				defer func() { os.Remove(mark.Name()); mark.Close() }()
				stopFront()
				frontWG.Wait()
				if base.Exists(filepath.Join(r.Root, "remote.enabled")) {
					_ = remoteAccess(r.Root).Command(context.Background(), "stop")
				}
				handed = true
				os.Remove(pid)
				pf.Close()
				l.Close()
				lock.Close()
				if err = activate(u); err != nil {
					fmt.Fprintln(os.Stderr, "troca de versão:", err)
				}
				return <-finished
			}
		}
		// Nothing running, or a version that cannot share the work: wait.
		if err := <-finished; err != nil || ctx.Err() != nil {
			u.Discard()
			return err
		}
		return u
	case <-signals:
		close(drain)
		return <-finished
	case err := <-finished:
		return err
	case <-ctx.Done():
		return nil
	}
}
func validateIdentity(ctx context.Context, root string, db *sql.DB) error {
	if err := event.Load(root); err != nil {
		return err
	}
	if event.PanelOnly() {
		var key string
		if db.QueryRow("SELECT value FROM config WHERE key='go_identity'").Scan(&key) != nil || key != event.PanelIdentity().Key() {
			return errors.New("identidade incompatível com a base local. Rode setup de novo")
		}
		return nil
	}
	s := slack.Client{Root: root}
	bot, err := s.Call(ctx, "auth.test", nil)
	if err != nil {
		return errors.New("bot Slack indisponível")
	}
	u, err := s.UserRead(ctx, "auth.test", nil)
	var key string
	if err != nil || u.Has("bot_id") || !bot.Has("bot_id") || event.Team != u.Str("team_id") || u.Str("user_id") != event.Owner || bot.Str("user_id") != event.BotUser || bot.Str("team_id") != u.Str("team_id") || db.QueryRow("SELECT value FROM config WHERE key='go_identity'").Scan(&key) != nil || key != event.Team+":"+event.Owner+":"+event.BotUser+":"+event.BotDM {
		return errors.New("identidade incompatível com a base local")
	}
	return nil
}
func dmContext(ctx context.Context, db *sql.DB, s slack.Client, args []string) error {
	if len(args) != 2 {
		return errors.New("uso: dm-context PEDIDO PÁGINA")
	}
	var raw string
	if err := db.QueryRow("SELECT event FROM jobs WHERE id=? AND status='running' AND kind='request'", args[0]).Scan(&raw); err != nil {
		return err
	}
	var e, page Event
	if json.Unmarshal([]byte(raw), &e) != nil || json.Unmarshal([]byte(args[1]), &page) != nil || !event.Personal(e) {
		return errors.New("pedido de DM inválido")
	}
	result, err := history.Page(ctx, s, e, page.Str("cursor"), page.Str("boundary"))
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
func livePID(root string) (int, error) {
	path := filepath.Join(root, "go-engine.pid")
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != syscall.EWOULDBLOCK {
		return 0, errors.New("controlador inativo")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 || syscall.Kill(pid, 0) != nil {
		return 0, fmt.Errorf("controlador indisponível")
	}
	return pid, nil
}
