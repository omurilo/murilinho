package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"murilinho/internal/event"
)

func TestSameThreadParallel(t *testing.T) {
	db := fixture(t)
	writeLog(t, db, first+"\n", true)
	if _, err := db.Exec("INSERT INTO sessions VALUES('DBOTDM:1','codex','original','0.9')"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	started := make(chan Job, 4)
	release := make(chan struct{})
	drain := make(chan struct{})
	d := Dispatcher{DB: db, Clock: func() time.Time { return time.Unix(110, 0) },
		Foreground: func(ctx context.Context, j Job) (string, error) {
			started <- j
			if j.ID == 1 {
				select {
				case <-release:
				case <-ctx.Done():
					return "", ctx.Err()
				}
			}
			return "resultado", nil
		}}
	stopped := make(chan error, 1)
	go func() { stopped <- d.Serve(ctx, drain) }()
	next := func() Job {
		select {
		case j := <-started:
			return j
		case <-ctx.Done():
			t.Fatal("agendador não avançou")
			return Job{}
		}
	}
	if j := next(); j.ID != 1 || j.Session != "original" {
		t.Fatal(j)
	}
	// Both messages arrive after the first call has started.
	third := strings.Replace(second, `"ts":"2"`, `"ts":"3"`, 1)
	independent := strings.Replace(second, "complemento", "em paralelo, consulta a fila do Murilinho", 1)
	writeLog(t, db, independent+"\n"+third+"\n", true)
	for {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM jobs WHERE (id=1 AND status='running') OR (id=2 AND status='ready') OR (id=3 AND status='pending')").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 3 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("estados inesperados")
		case <-time.After(time.Millisecond):
		}
	}
	var response, session string
	err := db.QueryRow(`SELECT response, (SELECT session_id FROM sessions WHERE conversation=jobs.conversation AND motor=jobs.motor)
 FROM jobs WHERE id=2 AND json_array_length(input_events)=1`).Scan(&response, &session)
	if err != nil || !strings.HasPrefix(response, "Consulta #2") || session != "original" {
		t.Fatal(response, session, err)
	}
	if _, err := db.Exec("UPDATE jobs SET status='done' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	close(release)
	for {
		result, err := db.Exec("UPDATE jobs SET status='done' WHERE id=1 AND status='ready'")
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := result.RowsAffected(); n == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("primeira tarefa não terminou")
		case <-time.After(time.Millisecond):
		}
	}
	if j := next(); j.ID != 3 || j.Background || j.Session != "original" {
		t.Fatal(j)
	}
	close(drain)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
}

func TestAmbiguousRequestsStayOrdered(t *testing.T) {
	for _, text := range []string{"?", "manda bala", "em paralelo, verifica isso", "depois consulta a fila", "outra coisa, pesquisa e envia o relatório", "em paralelo, consulta a fila do Murilinho e apaga a fila", "em paralelo, consulta a fila de staging depois da entrega", "modelo astra", "autorizar #1 #2"} {
		e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "text": text}
		if isIndependent(e) {
			t.Errorf("delegado indevidamente: %s", text)
		}
	}
	e := Event{"kind": "request", "user": "third-party", "channel": event.BotDM, "text": "em paralelo, consulta a fila do Murilinho"}
	if isIndependent(e) {
		t.Fatal("origem não autorizada")
	}
}
func TestLimitAndUncertain(t *testing.T) {
	db := fixture(t)
	independent := strings.Replace(second, "complemento", "em paralelo, consulta a fila do Murilinho", 1)
	writeLog(t, db, first+"\n"+independent+"\n", true)
	if _, err := db.Exec("INSERT INTO config VALUES('workers','1')"); err != nil {
		t.Fatal(err)
	}
	d := Dispatcher{DB: db, Clock: time.Now, Foreground: func(context.Context, Job) (string, error) { panic("interrompido") }}
	j, err := d.reserve()
	if err != nil || j == nil || j.ID != 1 {
		t.Fatal(j, err)
	}
	if other, err := d.reserve(); err != nil || other != nil {
		t.Fatal(other, err)
	}
	if err = d.work(context.Background(), *j); err != nil {
		t.Fatal(err)
	}
	var status string
	if err = db.QueryRow("SELECT status FROM jobs WHERE id=1").Scan(&status); err != nil || status != "needs_review" {
		t.Fatal(status, err)
	}
	read, err := d.reserve()
	if err != nil || read == nil || read.ID != 2 || !read.Background || read.Session != "" || read.Since != "" {
		t.Fatal(read, err)
	}
	stopped := make(chan struct{})
	close(stopped)
	if err := d.Serve(context.Background(), stopped); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT status FROM jobs WHERE id=2").Scan(&status); err != nil || status != "needs_review" {
		t.Fatal(status, err)
	}
	if retry, err := d.reserve(); err != nil || retry != nil {
		t.Fatal(retry, err)
	}
}

func TestBackgroundRespectsOlderPendingAndPreservesReadyOnRestart(t *testing.T) {
	db := fixture(t)
	independent := strings.Replace(second, "complemento", "em paralelo, consulta a fila do Murilinho", 1)
	writeLog(t, db, first+"\n"+independent+"\n", true)
	if _, err := db.Exec("UPDATE jobs SET not_before=120 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	d := Dispatcher{DB: db, Clock: func() time.Time { return time.Unix(110, 0) }, Foreground: func(context.Context, Job) (string, error) {
		t.Error("foreground inesperado")
		return "", nil
	}}
	if j, err := d.reserve(); err != nil || j != nil {
		t.Fatal(j, err)
	}
	if _, err := db.Exec("UPDATE jobs SET status='done' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	j, err := d.reserve()
	if err != nil || j == nil || !j.Background || j.ID != 2 {
		t.Fatal(j, err)
	}
	if err := d.work(context.Background(), *j); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	close(stopped)
	if err := d.Serve(context.Background(), stopped); err != nil {
		t.Fatal(err)
	}
	var state, response string
	err = db.QueryRow("SELECT status,response FROM jobs WHERE id=2").Scan(&state, &response)
	if err != nil || state != "ready" || !strings.HasPrefix(response, "Consulta #2") {
		t.Fatal(state, response, err)
	}
}
