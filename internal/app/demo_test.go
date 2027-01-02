package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"murilinho/internal/access"
	"murilinho/internal/approval"
	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/panel"
	"murilinho/internal/release"
	"murilinho/internal/room"
	"murilinho/internal/slack"
	"murilinho/internal/store"
	"murilinho/internal/works"
)

// TestDemoPanel serves the panel of an invented profile, for the pictures of
// the documentation. Never take them from a real one.
//
//	MURILINHO_DEMO=8790 go test -run TestDemoPanel -timeout 1h ./internal/app
func TestDemoPanel(t *testing.T) {
	address := os.Getenv("MURILINHO_DEMO")
	if address == "" {
		t.Skip("defina MURILINHO_DEMO com a porta")
	}
	var port int
	if _, err := fmt.Sscan(address, &port); err != nil {
		t.Fatal(err)
	}
	db, root, _ := panelFixture(t)
	demoProfile(t, db, root)
	prev := release.Version
	release.Version = "v1.3.0"
	defer func() { release.Version = prev }()
	names := map[string]string{"UANA0001": "Ana Prado", "UCAIO001": "Caio Nunes", "ULIA0001": "Lia Torres"}
	panel.Slack = func(string) slack.Request {
		return func(_ context.Context, _, method string, p map[string]any) (Event, error) {
			if name := names[fmt.Sprint(p["user"])]; method == "users.info" && name != "" {
				return Event{"user": Event{"real_name": name}}, nil
			}
			return nil, errors.New("demonstração")
		}
	}
	panel.Verify = func(string, Event) (Event, error) { return Event{"approval_verification": true}, nil }
	go func() {
		for {
			_, _ = db.Exec("INSERT OR REPLACE INTO config VALUES('heartbeat',?)", store.Now())
			time.Sleep(2 * time.Second)
		}
	}()
	page := panelProgram(root)
	talk, done := (Runtime{Root: root, DB: db}).openRoom()
	defer done()
	page.Room, page.Click = talk, func(context.Context, Event) error { return nil }
	demoRoom(t, db, talk)
	t.Log(http.ListenAndServe("127.0.0.1:"+address, panel.Handler(page, root, db, port)))
}

// demoRoom fills the conversation of the panel. The password is roomPass.
func demoRoom(t *testing.T, db *sql.DB, talk *room.Room) {
	if err := room.SetPassword(db, roomPass); err != nil {
		t.Fatal(err)
	}
	say := func(thread, text string, files ...Event) string {
		ts, err := talk.Say(thread, text, files, func(*sql.Tx, Event) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if thread == "" {
			thread = ts
		}
		return thread
	}
	post := func(thread, text string, blocks []Event) {
		p := Event{"channel": event.Room, "thread_ts": thread, "text": text}
		if blocks != nil {
			p["blocks"] = blocks
		}
		if _, err := talk.API(context.Background(), "bot_token", "chat.postMessage", p); err != nil {
			t.Fatal(err)
		}
	}
	old := say("", "quais PRs minhas estão abertas?")
	post(old, "Duas abertas, as duas com CI verde:\n- [#318](https://github.com/acme/loja/pull/318) Renovar o login sem derrubar o carrinho\n- [#321](https://github.com/acme/loja/pull/321) Limite de requisições\n\nA #318 só espera o teu ok.", nil)
	id, _, err := talk.Receive(strings.NewReader(strings.Repeat("loja;1\n", 2600)))
	if err != nil {
		t.Fatal(err)
	}
	sales := say("", "compara as vendas de dezembro com as de novembro", Event{"id": id, "name": "vendas-dezembro.csv"})
	post(sales, "Dezembro fechou **18% acima** de novembro. O maior salto foi em acessórios.", nil)
	if err := talk.Arrange(sales, "pin", ""); err != nil {
		t.Fatal(err)
	}
	thread := say("", "limpa os arquivos temporários do build da loja e roda os testes de novo")
	post(thread, "Achei **1,2 GB** em `build/tmp`, tudo gerado pelo build. Vou apagar e rodar os testes.\n\n| Pasta | Tamanho |\n| --- | --- |\n| build/tmp/cache | 940 MB |\n| build/tmp/out | 260 MB |", nil)
	view := approval.View("Claude · Bash", base.JSON(Event{"tool": "Bash", "input": Event{"command": "rm -r ~/projetos/loja/build/tmp && npm test", "description": "Apagar os temporários do build e rodar os testes"}}), "limpa os arquivos temporários do build da loja e roda os testes de novo", 52, 9, 90)
	blocks := approval.Buttons("x", "", 9, true, true)
	post(thread, approval.Text(view), append([]Event{approval.Block(view)}, blocks[1:]...))
	_, _ = talk.API(context.Background(), "bot_token", "assistant.threads.setStatus", Event{"channel_id": event.Room, "thread_ts": thread, "status": "aguardando tua aprovação aqui…"})
}

func demoProfile(t *testing.T, db *sql.DB, root string) {
	t.Helper()
	do := func(q string, args ...any) int64 {
		t.Helper()
		r, err := db.Exec(q, args...)
		if err != nil {
			t.Fatal(err, q)
		}
		id, _ := r.LastInsertId()
		return id
	}
	now := store.Now()
	do("DELETE FROM jobs")
	do("INSERT OR REPLACE INTO config VALUES('motor','claude'),('workers','8'),('permission_mode','perigoso')")
	n := int64(400)
	// add writes one request with its execution.
	add := func(user, thread, text, status string, created, took float64) int64 {
		n++
		e := Event{"kind": "request", "user": user, "channel": event.BotDM, "text": text, "ts": fmt.Sprintf("%.6f", created), "thread_ts": thread}
		if user != event.Owner {
			e["kind"] = "bot_mention"
		}
		do("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,model,created,updated) VALUES(?,?,?,?,?,?,'claude','opus',?,?)", n, fmt.Sprint("demo", n), base.JSON(e), e.Str("kind"), event.Conversation(e), status, created, created+took)
		var end any
		if status != "running" && status != "pending" {
			end = created + 3 + took
		}
		if status != "pending" {
			do("INSERT INTO job_runs(id,job_id,worker,started,heartbeat,finished,stage,usage_json) VALUES(?,?,?,?,?,?,?,?)", n, n, n%8, created+3, now, end, "Executando IA", base.JSON(Event{"output_tokens": 900 + int(took)*14, "input_tokens": 40000, "cached_input_tokens": 36000}))
		}
		return n
	}
	approve := func(job int64, at, wait float64, status string) {
		do("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,decided_at) VALUES(?,'{}',?,?,?,?,?,'slack',?)", job, approval.ToolScope, status, at, at+5400, event.Owner, at+wait)
	}

	// A month of ordinary days, quieter on weekends and without randomness.
	titles := []string{"Revisar a PR do carrinho", "Por que o build da loja quebrou?", "Resumir a thread do incidente", "Abrir PR com o texto novo do checkout", "Conferir o deploy de ontem", "Comparar duas bibliotecas de fila"}
	today := time.Now()
	for d := 29; d >= 0; d-- {
		day := time.Date(today.Year(), today.Month(), today.Day()-d, 9, 0, 0, 0, today.Location())
		count := 9 + d*7%11
		if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			count = 2
		}
		for i := range count {
			at := float64(day.Unix()) + float64(i*2400+d*37)
			if at > now-7200 {
				break
			}
			user := event.Owner
			if i%6 == 5 {
				user = "UANA0001"
			}
			took := float64(40 + (i*97+d*53)%620)
			job := add(user, fmt.Sprintf("%d.%06d", day.Unix(), i/3), titles[(i+d)%len(titles)], "done", at, took)
			if i%4 == 1 {
				status := "consumed"
				if (d+i)%13 == 0 {
					status = "denied"
				}
				approve(job, at+20, float64(25+(d*11+i)%90), status)
			}
			for k := range 6 {
				verdict := []string{"safe", "safe", "unsafe", "safe", "asked", "serious"}[(k+i+d)%6]
				if verdict == "serious" && d%3 != 0 {
					verdict = "safe"
				}
				do("INSERT INTO gate_decisions(job_id,run_id,at,verdict) VALUES(?,?,?,?)", job, job, at+float64(k), verdict)
			}
		}
	}
	for i, title := range []string{"Checkout sem recarregar a página", "Alerta de estoque negativo", "Troca da biblioteca de datas"} {
		at := now - float64(86400*(i+2))
		thread := fmt.Sprintf("%.0f.000900", at)
		job := add(event.Owner, thread, title, "done", at, float64(2400-i*500))
		do("INSERT INTO shared_handoffs VALUES(?,1,?,'claude',?,?)", event.BotDM+":"+thread, job, at, base.JSON(Event{"title": title}))
	}

	// Works in every situation.
	work := func(spec, title, status, note string, at int, parent, started float64, evidence ...string) (int64, string) {
		s, ok := works.Find(root, spec)
		if !ok {
			t.Fatal(spec)
		}
		thread := fmt.Sprintf("%.0f.000100", now-started)
		state := "done"
		if status == works.Running {
			state = "running"
		}
		job := add(event.Owner, thread, title, state, now-started, started/3)
		if state == "running" {
			do("UPDATE job_runs SET started=? WHERE id=?", now-260, job)
		}
		var id int64
		panelDo(t, db, func(tx *sql.Tx) (err error) {
			id, err = works.Create(tx, event.BotDM+":"+thread, event.Owner, job, int64(parent), title, s)
			return err
		})
		slice := started / float64(at+2)
		for i, p := range s.Phases {
			if i > at {
				break
			}
			begin := now - started + slice*float64(i)
			if i == at && status != works.Done {
				do("UPDATE work_phases SET state='active',started=? WHERE work_id=? AND pos=?", begin, id, i+1)
				break
			}
			text := p.Exit
			if i < len(evidence) {
				text = evidence[i]
			}
			do("UPDATE work_phases SET state='done',evidence=?,checked=?,started=?,finished=? WHERE work_id=? AND pos=?", text, p.Proof != works.ProofText, begin, begin+slice, id, i+1)
			do("INSERT INTO work_events(work_id,job_id,at,kind,text) VALUES(?,?,?,'done',?)", id, job, begin+slice, p.Title+": "+text)
		}
		do("UPDATE works SET status=?,note=?,created=?,updated=? WHERE id=?", status, note, now-started, now-60, id)
		do("UPDATE work_events SET at=? WHERE work_id=? AND kind='open'", now-started, id)
		return id, thread
	}
	checkout, _ := work("desenvolvedor", "Renovar o login sem derrubar o carrinho", works.WaitsOwner, "Posso mergear a PR 318? CI verde e revisão sem bloqueio.", 5, 0, 5400,
		"Renovar o acesso cinco minutos antes de vencer, sem perder o carrinho.",
		"3 commits em feat/renovar-login",
		"212 testes passaram, com o caso que falhava antes",
		"1 falha achada e corrigida: duas renovações ao mesmo tempo",
		"github.com/exemplo/loja/pull/318, CI verde")
	do("UPDATE work_phases SET rounds=1 WHERE work_id=? AND pos=2", checkout)
	do("UPDATE works SET plan_state='guide',plan=? WHERE id=?", base.JSON(Event{"resumo": "Renovar o acesso cinco minutos antes de vencer. Pronto quando o carrinho sobrevive à renovação e a suíte passa.", "passos": []string{"Renovar antes do vencimento, em sessao.go", "Impedir duas renovações ao mesmo tempo", "Cobrir os dois casos com teste"}}), checkout)
	_, running := work("investigador", "Achar os erros 403 do aviso de entrega", works.Running, "", 2, 0, 1500, "Só o parceiro de entregas, desde 10h52", "Primeiro erro três minutos depois do deploy do gateway")
	_, moving := work("operador", "Atualizar o banco nos três ambientes", works.Running, "", 2, 0, 2700, "Testes, homologação e produção, com volta testada", "Backup conferido, sem alertas abertos")
	do("UPDATE work_phases SET evidence='1 de 3 ambientes' WHERE state='active' AND title='Aplicar e conferir'")
	work("revisor", "Revisar o limite de requisições", works.WaitsOther, "Caio vai corrigir os dois achados. Volto amanhã às 10h.", 4, 0, 30000)
	work("arquiteto", "Escolher como guardar as imagens", works.Done, "", 6, 0, 90000)
	do("UPDATE job_runs SET stage=CASE job_id WHEN (SELECT id FROM jobs WHERE conversation=?) THEN 'Bash · Comparar as rotas antes e depois do deploy' ELSE 'Bash · Conferir a saúde depois da atualização' END WHERE finished IS NULL", event.BotDM+":"+running)
	do("INSERT INTO progress(job_id,at,kind,label) SELECT id,?,'message','Sobraram duas hipóteses de quatro: assinatura vencida e regra nova no gateway.' FROM jobs WHERE conversation=?", now-20, event.BotDM+":"+running)
	do("INSERT INTO progress(job_id,at,kind,label) SELECT id,?,'message','O ambiente de testes terminou igual ao de antes. Seguindo para homologação.' FROM jobs WHERE conversation=?", now-15, event.BotDM+":"+moving)

	// One approval waits for the owner.
	job := add(event.Owner, fmt.Sprintf("%.0f.000200", now-240), "Publica a versão nova da documentação", "running", now-240, 0)
	do("UPDATE job_runs SET stage='Aguardando aprovação' WHERE id=?", job)
	auth := do("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source) VALUES(?,?,?,'pending',?,?,?,'provider')", job, base.JSON(Event{"tool": "Bash", "input": Event{"command": "make publicar", "description": "Publicar a documentação no endereço público"}}), approval.ToolScope, now-60, now+5340, event.Owner)
	do("INSERT INTO jobs(event_key,event,kind,status,created,updated) VALUES(?,?,'system_notice','done',?,?)", fmt.Sprint("notice:approval:", auth), base.JSON(Event{"channel": "D0EXEMPLO", "delivery_ts": "1798800000.000100"}), now-60, now-60)

	for _, g := range []struct {
		user, capability string
		days             float64
	}{{"UANA0001", access.Build, 21}, {"UCAIO001", access.Read, 6}, {"ULIA0001", access.Read, 0}} {
		until := 0.0
		if g.days > 0 {
			until = now + g.days*86400
		}
		do("INSERT INTO access_grants VALUES(?,?,?,?)", g.user, g.capability, until, now-g.days*9000)
		do("INSERT INTO access_audit(at,action,user,capability,expires_at,source) VALUES(?,'grant',?,?,?,'panel')", now-86400*3, g.user, g.capability, until)
		do("INSERT INTO access_audit(at,action,user,capability,source) VALUES(?,'use',?,?,'x')", now-9000, g.user, g.capability)
	}
	for i, text := range []string{"Conferir se a importação da madrugada terminou", "Cobrar o Caio sobre os dois achados da revisão", "Lembrar de desligar o ambiente de testes"} {
		do("INSERT INTO reminders(job_id,event,motor,note,due,status,created) VALUES(?,?,'claude',?,?,'pending',?)", job, base.JSON(Event{"channel": event.BotDM, "ts": "1798800000.000100", "text": text}), text, float64(today.Truncate(time.Hour).Unix())+float64(i+2)*40000, now)
	}
	do("INSERT INTO agent_watches(job,url,thread,next,expires,state) VALUES(900,'https://github.com/exemplo/loja/pull/318','1798800000.000100',?,?,'CI passou')", now, now+60000)
}
