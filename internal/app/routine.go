package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/store"
)

// No routine may stop the service. A failure is logged and tried again with a
// growing delay while the other routines go on, and the owner is told once a
// day when it does not go away.
const (
	routineAlarm = 3 // failures in a row before telling the owner
	routineRest  = time.Minute
)

// errRoutineDone ends a routine that runs only once.
var errRoutineDone = errors.New("rotina concluída")

// guarded turns a panic into an error. The stack goes to the private log, and
// it holds only code addresses.
func guarded(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("pânico %T", p)
			if re, ok := p.(interface{ RuntimeError() }); ok {
				err = fmt.Errorf("pânico: %v", re)
			}
			fmt.Fprintf(os.Stderr, "%s %v\n%s\n", time.Now().Format(time.RFC3339), err, debug.Stack())
		}
	}()
	return fn()
}

func routineLog(name, msg string) {
	fmt.Fprintf(os.Stderr, "%s rotina %s: %s\n", time.Now().Format(time.RFC3339), name, base.SafeText(msg, 300))
}

// routineWait is the pause after a run. fails counts the failures in a row.
func routineWait(delay time.Duration, fails int) time.Duration {
	if fails == 0 {
		return delay
	}
	return min(max(delay, time.Second)<<min(fails-1, 6), max(delay, routineRest))
}

// keep repeats fn until ctx ends. A call under way ends normally: cutting a
// delivery would leave it uncertain.
func (r Runtime) keep(ctx context.Context, name string, delay time.Duration, fn func() error) {
	fails := 0
	for ctx.Err() == nil {
		began := time.Now()
		err := guarded(fn)
		if time.Since(began) > 10*time.Minute {
			fails = 0 // it worked for a while, so this is a new failure
		}
		switch {
		case err == errRoutineDone:
			return
		case ctx.Err() != nil:
			return
		case err != nil:
			fails++
			if fails&(fails-1) == 0 {
				routineLog(name, fmt.Sprintf("falha %d seguida: %v", fails, err))
			}
			if fails == routineAlarm {
				if err := guarded(func() error { return routineAlert(r.DB, name) }); err != nil {
					routineLog(name, "aviso não registrado")
				}
			}
		case fails > 0:
			if fails >= routineAlarm {
				routineLog(name, "recuperada")
			}
			fails = 0
		}
		select {
		case <-ctx.Done():
		case <-time.After(routineWait(delay, fails)):
		}
	}
}

func routineAlert(db *sql.DB, name string) error {
	now := store.Now()
	key := "routine:" + name + ":" + time.Now().Format("2006-01-02")
	text := "⚠️ A rotina " + name + " está falhando. O serviço continua no ar e ela segue tentando. O motivo está no go-engine.log."
	event := Event{"channel": event.BotDM, "kind": "system_notice", "ts": fmt.Sprint(now), "text": ""}
	return store.Tx(db, func(tx *sql.Tx) error {
		return store.Exec(tx, "INSERT OR IGNORE INTO jobs(event_key,event,status,response,created,updated,conversation,kind) VALUES(?,?,'ready',?,?,?,?,'system_notice')", "notice:"+key, base.JSON(event), text, now, now, "system:"+key)
	})
}

// quarantine takes a record that cannot be handled out of the way, so the ones
// behind it go on. What may already have reached Slack is never sent again.
func quarantine(q interface {
	Exec(string, ...any) (sql.Result, error)
}, id int64, cause string) error {
	_, err := q.Exec("UPDATE jobs SET status=CASE status WHEN 'sending' THEN 'delivery_uncertain' ELSE 'needs_review' END,error=?,updated=? WHERE id=?", cause, store.Now(), id)
	if err == nil {
		routineLog("fila", fmt.Sprintf("pedido #%d separado para revisão: %s", id, cause))
	}
	return err
}

const (
	causeDelivery = "delivery:invalid"
	causeEvent    = "event:invalid"
)

// within runs fn so that its failure undoes only its own changes.
func within(tx *sql.Tx, fn func() error) error {
	if _, err := tx.Exec("SAVEPOINT item"); err != nil {
		return err
	}
	err := guarded(fn)
	if err != nil {
		if _, e := tx.Exec("ROLLBACK TO item"); e != nil {
			return errors.Join(errItemLost, err, e)
		}
	}
	if _, e := tx.Exec("RELEASE item"); e != nil {
		return errors.Join(errItemLost, err, e)
	}
	return err
}

// errItemLost means the database itself failed, not the item.
var errItemLost = errors.New("banco indisponível")
