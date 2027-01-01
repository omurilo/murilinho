package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDemoPanel serves the panel of an invented profile, for the pictures of
// the documentation. Never take them from a real one.
//
//	MURILINHO_DEMO=8790 go test -run TestDemoPanel -timeout 1h .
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
	prev := buildVersion
	buildVersion = "v1.3.0"
	defer func() { buildVersion = prev }()
	names := map[string]string{"UANA0001": "Ana Prado", "UCAIO001": "Caio Nunes", "ULIA0001": "Lia Torres"}
	panelSlack = func(string) slackRequest {
		return func(_ context.Context, _, method string, p map[string]any) (Event, error) {
			if name := names[fmt.Sprint(p["user"])]; method == "users.info" && name != "" {
				return Event{"user": Event{"real_name": name}}, nil
			}
			return nil, errors.New("demonstração")
		}
	}
	panelVerify = func(string, Event) (Event, error) { return Event{"approval_verification": true}, nil }
	go func() {
		for {
			_, _ = db.Exec("INSERT OR REPLACE INTO config VALUES('heartbeat',?)", unixNow())
			time.Sleep(2 * time.Second)
		}
	}()
	t.Log(http.ListenAndServe("127.0.0.1:"+address, panelHandler(root, db, port)))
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
	now := unixNow()
	do("DELETE FROM jobs")
	do("INSERT OR REPLACE INTO config VALUES('motor','claude'),('workers','8'),('permission_mode','perigoso')")
	n := int64(400)
	// add writes one request with its execution.
	add := func(user, thread, text, status string, created, took float64) int64 {
		n++
		e := Event{"kind": "request", "user": user, "channel": botDM, "text": text, "ts": fmt.Sprintf("%.6f", created), "thread_ts": thread}
		if user != owner {
			e["kind"] = "bot_mention"
		}
		do("INSERT INTO jobs(id,event_key,event,kind,conversation,status,motor,model,created,updated) VALUES(?,?,?,?,?,?,'claude','opus',?,?)", n, fmt.Sprint("demo", n), jsonText(e), e.str("kind"), e.conversation(), status, created, created+took)
		var end any
		if status != "running" && status != "pending" {
			end = created + 3 + took
		}
		if status != "pending" {
			do("INSERT INTO job_runs(id,job_id,worker,started,heartbeat,finished,stage,usage_json) VALUES(?,?,?,?,?,?,?,?)", n, n, n%8, created+3, now, end, "Executando IA", jsonText(Event{"output_tokens": 900 + int(took)*14, "input_tokens": 40000, "cached_input_tokens": 36000}))
		}
		return n
	}
	approve := func(job int64, at, wait float64, status string) {
		do("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source,decided_at) VALUES(?,'{}',?,?,?,?,?,'slack',?)", job, nativeScope, status, at, at+5400, owner, at+wait)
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
			user := owner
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
		job := add(owner, thread, title, "done", at, float64(2400-i*500))
		do("INSERT INTO shared_handoffs VALUES(?,1,?,'claude',?,?)", botDM+":"+thread, job, at, jsonText(Event{"title": title}))
	}

	// Works in every situation.
	work := func(spec, title, status, note string, at int, parent, started float64, evidence ...string) (int64, string) {
		s, ok := findSpecialist(root, spec)
		if !ok {
			t.Fatal(spec)
		}
		thread := fmt.Sprintf("%.0f.000100", now-started)
		state := "done"
		if status == workRunning {
			state = "running"
		}
		job := add(owner, thread, title, state, now-started, started/3)
		if state == "running" {
			do("UPDATE job_runs SET started=? WHERE id=?", now-260, job)
		}
		var id int64
		panelDo(t, db, func(tx *sql.Tx) (err error) {
			id, err = createWork(tx, botDM+":"+thread, owner, job, int64(parent), title, s)
			return err
		})
		slice := started / float64(at+2)
		for i, p := range s.phases {
			if i > at {
				break
			}
			begin := now - started + slice*float64(i)
			if i == at && status != workDone {
				do("UPDATE work_phases SET state='active',started=? WHERE work_id=? AND pos=?", begin, id, i+1)
				break
			}
			text := p.exit
			if i < len(evidence) {
				text = evidence[i]
			}
			do("UPDATE work_phases SET state='done',evidence=?,checked=?,started=?,finished=? WHERE work_id=? AND pos=?", text, p.proof != proofText, begin, begin+slice, id, i+1)
			do("INSERT INTO work_events(work_id,job_id,at,kind,text) VALUES(?,?,?,'done',?)", id, job, begin+slice, p.title+": "+text)
		}
		do("UPDATE works SET status=?,note=?,created=?,updated=? WHERE id=?", status, note, now-started, now-60, id)
		do("UPDATE work_events SET at=? WHERE work_id=? AND kind='open'", now-started, id)
		return id, thread
	}
	checkout, _ := work("desenvolvedor", "Renovar o login sem derrubar o carrinho", workOwner, "Posso mergear a PR 318? CI verde e revisão sem bloqueio.", 5, 0, 5400,
		"Renovar o acesso cinco minutos antes de vencer, sem perder o carrinho.",
		"3 commits em feat/renovar-login",
		"212 testes passaram, com o caso que falhava antes",
		"1 falha achada e corrigida: duas renovações ao mesmo tempo",
		"github.com/exemplo/loja/pull/318, CI verde")
	do("UPDATE work_phases SET rounds=1 WHERE work_id=? AND pos=2", checkout)
	do("UPDATE works SET plan_state='guide',plan=? WHERE id=?", jsonText(Event{"resumo": "Renovar o acesso cinco minutos antes de vencer. Pronto quando o carrinho sobrevive à renovação e a suíte passa.", "passos": []string{"Renovar antes do vencimento, em sessao.go", "Impedir duas renovações ao mesmo tempo", "Cobrir os dois casos com teste"}}), checkout)
	_, running := work("investigador", "Achar os erros 403 do aviso de entrega", workRunning, "", 2, 0, 1500, "Só o parceiro de entregas, desde 10h52", "Primeiro erro três minutos depois do deploy do gateway")
	_, moving := work("operador", "Atualizar o banco nos três ambientes", workRunning, "", 2, 0, 2700, "Testes, homologação e produção, com volta testada", "Backup conferido, sem alertas abertos")
	do("UPDATE work_phases SET evidence='1 de 3 ambientes' WHERE state='active' AND title='Aplicar e conferir'")
	work("revisor", "Revisar o limite de requisições", workOther, "Caio vai corrigir os dois achados. Volto amanhã às 10h.", 4, 0, 30000)
	work("arquiteto", "Escolher como guardar as imagens", workDone, "", 6, 0, 90000)
	do("UPDATE job_runs SET stage=CASE job_id WHEN (SELECT id FROM jobs WHERE conversation=?) THEN 'Bash · Comparar as rotas antes e depois do deploy' ELSE 'Bash · Conferir a saúde depois da atualização' END WHERE finished IS NULL", botDM+":"+running)
	do("INSERT INTO progress(job_id,at,kind,label) SELECT id,?,'message','Sobraram duas hipóteses de quatro: assinatura vencida e regra nova no gateway.' FROM jobs WHERE conversation=?", now-20, botDM+":"+running)
	do("INSERT INTO progress(job_id,at,kind,label) SELECT id,?,'message','O ambiente de testes terminou igual ao de antes. Seguindo para homologação.' FROM jobs WHERE conversation=?", now-15, botDM+":"+moving)

	// One approval waits for the owner.
	job := add(owner, fmt.Sprintf("%.0f.000200", now-240), "Publica a versão nova da documentação", "running", now-240, 0)
	do("UPDATE job_runs SET stage='Aguardando aprovação' WHERE id=?", job)
	auth := do("INSERT INTO task_authorizations(job_id,proposal,scope,status,created,expires_at,actor,source) VALUES(?,?,?,'pending',?,?,?,'provider')", job, jsonText(Event{"tool": "Bash", "input": Event{"command": "make publicar", "description": "Publicar a documentação no endereço público"}}), nativeScope, now-60, now+5340, owner)
	do("INSERT INTO jobs(event_key,event,kind,status,created,updated) VALUES(?,?,'system_notice','done',?,?)", fmt.Sprint("notice:approval:", auth), jsonText(Event{"channel": "D0EXEMPLO", "delivery_ts": "1798800000.000100"}), now-60, now-60)

	for _, g := range []struct {
		user, capability string
		days             float64
	}{{"UANA0001", capBuild, 21}, {"UCAIO001", capRead, 6}, {"ULIA0001", capRead, 0}} {
		until := 0.0
		if g.days > 0 {
			until = now + g.days*86400
		}
		do("INSERT INTO access_grants VALUES(?,?,?,?)", g.user, g.capability, until, now-g.days*9000)
		do("INSERT INTO access_audit(at,action,user,capability,expires_at,source) VALUES(?,'grant',?,?,?,'panel')", now-86400*3, g.user, g.capability, until)
		do("INSERT INTO access_audit(at,action,user,capability,source) VALUES(?,'use',?,?,'x')", now-9000, g.user, g.capability)
	}
	for i, text := range []string{"Conferir se a importação da madrugada terminou", "Cobrar o Caio sobre os dois achados da revisão", "Lembrar de desligar o ambiente de testes"} {
		do("INSERT INTO reminders(job_id,event,motor,note,due,status,created) VALUES(?,?,'claude',?,?,'pending',?)", job, jsonText(Event{"channel": botDM, "ts": "1798800000.000100", "text": text}), text, float64(today.Truncate(time.Hour).Unix())+float64(i+2)*40000, now)
	}
	do("INSERT INTO agent_watches(job,url,thread,next,expires,state) VALUES(900,'https://github.com/exemplo/loja/pull/318','1798800000.000100',?,?,'CI passou')", now, now+60000)
}

// TestDemoWindow serves the window of the Escuta with invented sessions and an
// invented call.
//
//	MURILINHO_DEMO_ESCUTA=1 go test -v -run TestDemoWindow -timeout 1h .
func TestDemoWindow(t *testing.T) {
	if os.Getenv("MURILINHO_DEMO_ESCUTA") == "" {
		t.Skip("defina MURILINHO_DEMO_ESCUTA")
	}
	c := windowFixture(t)
	key, _ := c.w.desk.keys.get("archive-v1", false)
	c.w.desk.out = os.Stdout
	if err := os.Mkdir(filepath.Join(c.w.desk.folder, "motor"), 0700); err != nil {
		t.Fatal(err)
	}
	tools := t.TempDir()
	for _, path := range []string{filepath.Join(c.w.desk.folder, "motor", "escuta-asr"), filepath.Join(tools, "pactl"), filepath.Join(tools, "parec"), filepath.Join(tools, "rclone")} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", tools+":"+os.Getenv("PATH"))
	said := []string{"Bom dia. Vamos fechar o que falta para o checkout novo.", "O PIX ficou pronto ontem. Falta revisar o texto do comprovante.", "Eu reviso hoje. A publicação pode ficar para quinta?", "Pode. Quinta às dez, e a Lia acompanha os erros na primeira hora.", "Combinado. Então são dois cards, o texto e o acompanhamento."}
	entries, _ := os.ReadDir(c.w.desk.folder)
	for _, e := range entries {
		if escutaID.MatchString(e.Name()) {
			_ = os.RemoveAll(filepath.Join(c.w.desk.folder, e.Name()))
		}
	}
	old, _ := createEscuta(c.w.desk.folder, key)
	rec := escutaRecording{Created: float64(time.Now().Add(-26*time.Hour).Unix() - escutaEpoch), Source: "Slack", Closed: true}
	for i, text := range said {
		track := trackApp
		if i%2 == 1 {
			track = trackMic
		}
		rec.Phrases = append(rec.Phrases, escutaPhrase{ID: fmt.Sprint(i), Track: track, Start: float64(i) * 6, End: float64(i)*6 + 5, Text: text})
	}
	if err := old.store(make([]int16, escutaRate*30), 0); err != nil {
		t.Fatal(err)
	}
	rec.Chunks = []escutaChunk{{trackApp, 0, escutaRate * 30}}
	if err := old.save(rec); err != nil {
		t.Fatal(err)
	}
	openFeed = func(context.Context, ...string) (*feed, error) {
		pcm := make([]int16, escutaRate*3600)
		for i := range pcm {
			pcm[i] = 100
		}
		return &feed{pcm: pcm}, nil
	}
	c.w.apps = func(context.Context) ([]string, error) { return []string{"Firefox", "Slack"}, nil }
	c.w.begin = func(_ context.Context, app, _, _ string, mic bool) (*capture, error) {
		a, err := createEscuta(c.w.desk.folder, key)
		if err != nil {
			return nil, err
		}
		go func() {
			for _, text := range said {
				time.Sleep(700 * time.Millisecond)
				c.w.say("Reunião · "+text, "")
			}
			c.w.say("", "E quem avisa o time de")
		}()
		x := &capture{archive: a, asr: fakeASR(t), app: app, mic: mic, streams: func(context.Context) ([]soundStream, error) { return []soundStream{{1, app, "", 0}}, nil },
			news: func(context.Context) <-chan struct{} { return nil }, alive: func(int) bool { return true }, rec: escutaRecording{Created: float64(time.Now().Unix() - escutaEpoch), Source: app}}
		return x, a.save(x.rec)
	}
	if app := os.Getenv("MURILINHO_DEMO_APP"); app != "" {
		if err := c.w.native(context.Background(), app); err != nil {
			t.Fatal(err)
		}
		return
	}
	for {
		fmt.Println("JANELA", c.w.address())
		time.Sleep(20 * time.Second)
	}
}
