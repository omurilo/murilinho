package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"murilinho/internal/engine"
	"murilinho/internal/gate"
	"murilinho/internal/message"
)

// No test may reach a real model. Each one sets its own reading.
func init() {
	consultClassify = func(context.Context, string, string, []string) (bool, error) { return false, nil }
}

func readsAs(t *testing.T, f func(string, []string) (bool, error)) {
	prev := consultClassify
	consultClassify = func(_ context.Context, _, message string, unfinished []string) (bool, error) {
		return f(message, unfinished)
	}
	t.Cleanup(func() { consultClassify = prev })
}

func busyThread(t *testing.T) *sql.DB {
	t.Helper()
	db := fixture(t)
	writeLog(t, db, first+"\n", true)
	take(t, db)
	writeLog(t, db, first+"\n"+second+"\n", true)
	if parallelState(t, db, 2) != "ask" {
		t.Fatal("pedido da thread ocupada sem pergunta")
	}
	return db
}

func TestConsultRunsAtOnce(t *testing.T) {
	db := busyThread(t)
	readsAs(t, func(message string, unfinished []string) (bool, error) {
		if message != "complemento" || len(unfinished) != 1 || unfinished[0] == "" {
			t.Errorf("leitura com dados errados %q %q", message, unfinished)
		}
		return true, nil
	})
	silent := func(context.Context, string, map[string]any) (Event, error) {
		t.Fatal("consulta não pergunta nada")
		return nil, nil
	}
	if err := (Runtime{DB: db}).offer(context.Background(), silent); err != nil || parallelState(t, db, 2) != stateConsult {
		t.Fatal(err, parallelState(t, db, 2))
	}
	// Another message right behind it keeps its own turn, never in the same run.
	writeLog(t, db, first+"\n"+second+"\n"+third+"\n", true)
	j := take(t, db)
	if j == nil || j.ID != 2 || !j.Parallel || !j.Consult || j.Session != "" || len(j.Events) != 1 {
		t.Fatalf("consulta deve rodar em sessão própria %+v", j)
	}
	p := (Runtime{}).prompt(*j, nil, "{}", "", false, false)
	if !strings.Contains(p, "CONSULTA PARALELA") || strings.Contains(p, "PEDIDO PARALELO") {
		t.Fatal("orientação da consulta ausente")
	}
	if take(t, db) != nil || parallelState(t, db, 3) != "ask" {
		t.Fatal("o pedido seguinte deve esperar")
	}
}

func TestConsultDoubtKeepsQuestion(t *testing.T) {
	for name, answer := range map[string]func() (bool, error){
		"ação":  func() (bool, error) { return false, nil },
		"falha": func() (bool, error) { return true, errors.New("sem modelo") },
	} {
		db := busyThread(t)
		readsAs(t, func(string, []string) (bool, error) { return answer() })
		asked := 0
		call := func(context.Context, string, map[string]any) (Event, error) { asked++; return Event{"ok": true}, nil }
		if err := (Runtime{DB: db}).offer(context.Background(), call); err != nil || asked != 1 || parallelState(t, db, 2) != "asked" || take(t, db) != nil {
			t.Fatal(name, err, asked, parallelState(t, db, 2))
		}
	}
}

// The thread gets free while the model reads: the request already has its turn.
func TestConsultTooLate(t *testing.T) {
	for _, consult := range []bool{true, false} {
		db := busyThread(t)
		readsAs(t, func(string, []string) (bool, error) {
			if _, err := db.Exec("UPDATE jobs SET status='done' WHERE id=1"); err != nil {
				t.Fatal(err)
			}
			if j := take(t, db); j == nil || j.ID != 2 || j.Parallel {
				t.Fatal("vez normal da thread")
			}
			return consult, nil
		})
		none := func(context.Context, string, map[string]any) (Event, error) {
			t.Fatal("pergunta com o pedido em execução")
			return nil, nil
		}
		if err := (Runtime{DB: db}).offer(context.Background(), none); err != nil || parallelState(t, db, 2) == stateConsult {
			t.Fatal(err, parallelState(t, db, 2))
		}
	}
}

func TestConsultVerdict(t *testing.T) {
	for raw, want := range map[string]string{`{"result":"CONSULT"}`: "sim", `{"result":" WAIT.\n"}`: "não", `{"result":"CONSULT, it asks"}`: "erro", `{"result":"CONSULT","is_error":true}`: "erro", `{"result":""}`: "erro", `CONSULT`: "erro"} {
		ok, err := consultVerdict([]byte(raw))
		got := map[bool]string{true: "sim", false: "não"}[ok]
		if err != nil {
			got = "erro"
		}
		if got != want {
			t.Error(raw, got)
		}
	}
}

// A wrong reading of the message must not change anything: a released
// conversation or the admin mode approve writes only outside a consultation.
func TestConsultNeverChangesAlone(t *testing.T) {
	prev := gate.Classify
	gate.Classify = func(string, bool) func(context.Context, string, string) (string, error) {
		return func(_ context.Context, _, command string) (string, error) {
			if strings.Contains(command, "touch") {
				return gate.Unsafe, nil
			}
			return gate.Safe, nil
		}
	}
	defer func() { gate.Classify = prev }()
	for _, mode := range []string{engine.ModeRisk, engine.ModeAdmin} {
		for _, state := range []string{stateConsult, "parallel"} {
			db, dir, _ := panelFixture(t)
			c := &renewCase{db: db}
			c.r = Runtime{Root: dir, DB: db, History: func(context.Context, Event, string) ([]Event, error) { return nil, nil }}
			ran := false
			c.r.Execute = func(_ context.Context, req engine.Request) (string, string, map[string]int, error) {
				ran = true
				if got, want := req.Auto(engine.ClaudeTool, gateAction("touch /tmp/x$(date)")), state != stateConsult; got != want {
					t.Errorf("%s %s: alteração liberada=%v", mode, state, got)
				}
				if !req.Auto(engine.ClaudeTool, gateAction("for f in a b; do head $f; done")) {
					t.Errorf("%s %s: leitura deveria rodar", mode, state)
				}
				return "s", "pronto", nil, nil
			}
			panelDo(t, db, func(tx *sql.Tx) error {
				if _, err := tx.Exec("UPDATE jobs SET status='pending',motor='claude';INSERT INTO parallel_jobs SELECT id,'" + state + "',0,0 FROM jobs;INSERT OR REPLACE INTO config VALUES('permission_mode','" + mode + "')"); err != nil {
					return err
				}
				var talk string
				if err := tx.QueryRow("SELECT conversation FROM jobs WHERE id=1").Scan(&talk); err != nil {
					return err
				}
				return gate.ReleaseTalk(tx, talk)
			})
			c.run(t)
			if !ran {
				t.Fatal("não executou")
			}
		}
	}
}

func TestConsultAsksBeforeSending(t *testing.T) {
	db, _, _ := panelFixture(t)
	if _, err := db.Exec("INSERT OR REPLACE INTO config VALUES('permission_mode','" + engine.ModeAdmin + "')"); err != nil {
		t.Fatal(err)
	}
	for _, consult := range []bool{true, false} {
		asked := false
		m := message.Messenger{DB: db, Job: 1, Run: 1, Consult: consult, Approve: func(Event) bool { asked = true; return false }}
		if m.Allowed(Event{"as": "bot"}) == consult || asked != consult {
			t.Fatal(consult, asked)
		}
	}
}
