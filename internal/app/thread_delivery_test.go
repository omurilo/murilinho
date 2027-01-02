package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"murilinho/internal/event"
	"murilinho/internal/slack"
)

func TestIndependentReplyBeforeOriginal(t *testing.T) {
	db := fixture(t)
	writeLog(t, db, first+"\n", true)
	original := take(t, db)
	if original == nil {
		t.Fatal("primeiro pedido não reservado")
	}
	query := strings.Replace(second, "complemento", "em paralelo, consulta a fila do Murilinho", 1)
	writeLog(t, db, query+"\n", true)
	d := Dispatcher{DB: db, Clock: time.Now, Foreground: func(context.Context, Job) (string, error) { return "investigação concluída", nil }}
	quick, err := d.reserve()
	if err != nil || quick == nil || !quick.Background {
		t.Fatal(quick, err)
	}
	ctx := context.Background()
	var posts []slack.Post
	send := func(_ context.Context, p slack.Post) (slack.Receipt, error) {
		posts = append(posts, p)
		return slack.Receipt{OK: true, TS: "900.123"}, nil
	}
	for _, j := range []*Job{quick, original} {
		if err = d.work(ctx, *j); err != nil {
			t.Fatal(err)
		}
		if sent, err := deliverOne(ctx, db, send, time.Now); err != nil || !sent {
			t.Fatal(err)
		}
	}
	if len(posts) != 2 || posts[0].ClientID == posts[1].ClientID || !strings.HasPrefix(posts[0].Text, "Consulta #2") || posts[1].Text != "investigação concluída" {
		t.Fatal("correlação de respostas incorreta")
	}
	for _, p := range posts {
		if p.Thread != "1" || p.Channel != event.BotDM {
			t.Fatal("thread incorreta")
		}
	}
}
