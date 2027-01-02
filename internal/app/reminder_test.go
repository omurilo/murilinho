package app

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/message"
	"murilinho/internal/models"
	"murilinho/internal/reminder"
)

func reminderCall(m *message.Messenger, tool string, in Event) (string, error) {
	return m.Handle(context.Background(), 1, Event{"tool": tool, "input": in})
}

func TestReminderFires(t *testing.T) {
	m, calls, asked := messageFixture(t, engine.ModeAsk)
	// Marks of the first run must not return with the request.
	m.Origin["_review_resume"], m.Origin["_menu_click"] = true, true
	if _, err := m.DB.Exec("UPDATE jobs SET input_events=? WHERE id=1", base.JSON([]Event{m.Origin})); err != nil {
		t.Fatal(err)
	}
	out, err := reminderCall(m, reminder.Set, Event{"quando": "1h", "anotacao": "conferir as respostas"})
	if err != nil || !strings.Contains(out, "#1") || len(*asked) != 0 || len(posts(*calls)) != 0 {
		t.Fatal(out, err)
	}
	r := Runtime{DB: m.DB}
	count := func() (n int) {
		if err := m.DB.QueryRow("SELECT count(*) FROM jobs WHERE id>1").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := reminder.Fire(context.Background(), r.DB, time.Now(), models.Topic); err != nil || count() != 0 {
		t.Fatal("antes da hora", err)
	}
	later := time.Now().Add(61 * time.Minute)
	for range 3 {
		if err := reminder.Fire(context.Background(), r.DB, later, models.Topic); err != nil {
			t.Fatal(err)
		}
	}
	if count() != 1 {
		t.Fatal("deveria disparar uma vez", count())
	}
	if _, err := m.DB.Exec("UPDATE jobs SET status='done' WHERE id=1; UPDATE job_runs SET finished=1"); err != nil {
		t.Fatal(err)
	}
	var j *Job
	panelDo(t, m.DB, func(tx *sql.Tx) (err error) { j, err = claim(tx, float64(later.Unix())+10); return })
	if j == nil || len(j.Events) != 1 {
		t.Fatal("não entrou na fila", j)
	}
	e := j.Events[0]
	mark := obj(e["_reminder"])
	if !event.FromOwner(e) || e.Str("text") != m.Origin.Str("text") || event.Thread(e) != event.Thread(m.Origin) || e.Str("ts") != m.Origin.Str("ts") || j.Motor != "codex" {
		t.Fatal(e, j.Motor)
	}
	if e.Has("_review_resume") || e.Has("_menu_click") || mark.Str("note") != "conferir as respostas" || mark.Str("due") == "" {
		t.Fatal(e)
	}
	if !strings.Contains(r.prompt(*j, nil, "{}", "", false, false), "LEMBRETE DISPARADO") {
		t.Fatal("sem instrução do lembrete")
	}
	// The approval rules read the owner's words, never the note.
	said, _ := gate.New(m.DB, "", "claude", j.ID, 0, nil).OwnWords(j.Events, j.Conversation)
	if len(said) != 1 || strings.Contains(said[0], "conferir as respostas") {
		t.Fatal("anotação virou palavra do dono", said)
	}
	// A returned request may schedule again, but not forever.
	m.Job, m.Origin = j.ID, e
	if _, err := reminderCall(m, reminder.Set, Event{"quando": "1h", "anotacao": "de novo"}); err != nil {
		t.Fatal(err)
	}
	mark["chain"] = float64(reminder.ChainLimit)
	if _, err := reminderCall(m, reminder.Set, Event{"quando": "1h", "anotacao": "de novo"}); err == nil {
		t.Fatal("sem limite de repetição")
	}
}

func TestReminderRefuses(t *testing.T) {
	m, _, _ := messageFixture(t, engine.ModeAdmin)
	ok := Event{"quando": "1h", "anotacao": "ver"}
	for name, in := range map[string]Event{
		"sem nota":   {"quando": "1h", "anotacao": " "},
		"nota longa": {"quando": "1h", "anotacao": strings.Repeat("a", reminder.NoteLimit+1)},
		"sem hora":   {"anotacao": "ver"},
	} {
		if _, err := reminderCall(m, reminder.Set, in); err == nil {
			t.Error(name)
		}
	}
	owned := m.Origin
	guest := Event{"kind": "bot_dm", "user": "UOUTRA001", "channel": "D1", "ts": "1", "text": "oi"}
	m.Origin = guest
	if _, err := reminderCall(m, reminder.Set, ok); err == nil {
		t.Error("terceiro agendou")
	}
	m.Origin, m.Consult = owned, true
	if _, err := reminderCall(m, reminder.Set, ok); err == nil {
		t.Error("consulta agendou")
	}
	m.Consult = false
	// A second voice in the same batch is not the owner.
	for i := range reminder.Pending {
		if _, err := reminderCall(m, reminder.Set, ok); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := reminderCall(m, reminder.Set, ok); err == nil {
		t.Error("sem limite na fila")
	}
}

func TestReminderCommands(t *testing.T) {
	m, _, _ := messageFixture(t, engine.ModeRisk)
	say := func(text string) (out string) {
		e := Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "ts": "9", "text": text}
		panelDo(t, m.DB, func(tx *sql.Tx) (err error) { out, err = agentCommand(tx, 1, e); return })
		return
	}
	if out := say("lembretes"); !strings.Contains(out, "Nenhum") {
		t.Fatal(out)
	}
	if _, err := reminderCall(m, reminder.Set, Event{"quando": "1h", "anotacao": "ver a pipeline"}); err != nil {
		t.Fatal(err)
	}
	if out := say("Lembretes"); !strings.Contains(out, "#1") || !strings.Contains(out, "ver a pipeline") {
		t.Fatal(out)
	}
	for _, want := range []string{"cancelado.", "inexistente"} {
		if out := say("cancelar lembrete #1"); !strings.Contains(out, want) {
			t.Fatal(out)
		}
	}
	if err := reminder.Fire(context.Background(), m.DB, time.Now().Add(2*time.Hour), models.Topic); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := m.DB.QueryRow("SELECT count(*) FROM jobs").Scan(&n); err != nil || n != 1 {
		t.Fatal("cancelado disparou", n, err)
	}
	if out := say("me lembra dos lembretes amanhã"); out != "" {
		t.Fatal("texto livre virou comando", out)
	}
}
