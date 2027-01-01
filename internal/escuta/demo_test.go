package escuta

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDemoWindow serves the window of the Escuta with invented sessions and an
// invented call.
//
//	MURILINHO_DEMO_ESCUTA=1 go test -v -run TestDemoWindow -timeout 1h ./internal/escuta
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
		if sessionID.MatchString(e.Name()) {
			_ = os.RemoveAll(filepath.Join(c.w.desk.folder, e.Name()))
		}
	}
	old, _ := createArchive(c.w.desk.folder, key)
	rec := recording{Created: float64(time.Now().Add(-26*time.Hour).Unix() - epoch), Source: "Slack", Closed: true}
	for i, text := range said {
		track := trackApp
		if i%2 == 1 {
			track = trackMic
		}
		rec.Phrases = append(rec.Phrases, phrase{ID: fmt.Sprint(i), Track: track, Start: float64(i) * 6, End: float64(i)*6 + 5, Text: text})
	}
	if err := old.store(make([]int16, sampleRate*30), 0); err != nil {
		t.Fatal(err)
	}
	rec.Chunks = []chunk{{trackApp, 0, sampleRate * 30}}
	if err := old.save(rec); err != nil {
		t.Fatal(err)
	}
	openFeed = func(context.Context, ...string) (*feed, error) {
		pcm := make([]int16, sampleRate*3600)
		for i := range pcm {
			pcm[i] = 100
		}
		return &feed{pcm: pcm}, nil
	}
	c.w.apps = func(context.Context) ([]string, error) { return []string{"Firefox", "Slack"}, nil }
	c.w.begin = func(_ context.Context, app, _, _ string, mic bool) (*capture, error) {
		a, err := createArchive(c.w.desk.folder, key)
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
			news: func(context.Context) <-chan struct{} { return nil }, alive: func(int) bool { return true }, rec: recording{Created: float64(time.Now().Unix() - epoch), Source: app}}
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
