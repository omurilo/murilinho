package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Sound on Linux comes through the PulseAudio protocol, which PipeWire speaks
// too. Only the streams of the chosen application are heard, one by one, so the
// rest of the computer stays out.
type soundStream struct {
	index       int
	app, binary string
	pid         int
}

func (s soundStream) name() string {
	if s.app != "" {
		return s.app
	}
	return s.binary
}

func parseStreams(raw []byte) ([]soundStream, error) {
	var list []struct {
		Index      int            `json:"index"`
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, errors.New("não entendi a lista de sons do sistema")
	}
	var out []soundStream
	for _, s := range list {
		p := Event(s.Properties)
		pid, _ := strconv.Atoi(p.str("application.process.id"))
		one := soundStream{index: s.Index, app: p.str("application.name"), binary: p.str("application.process.binary"), pid: pid}
		if one.name() != "" {
			out = append(out, one)
		}
	}
	return out, nil
}

func listStreams(ctx context.Context) ([]soundStream, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pactl", "-f", "json", "list", "sink-inputs")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.New("não consegui falar com o som do sistema. Confira se há PulseAudio ou PipeWire rodando nesta sessão")
	}
	return parseStreams(out)
}

// streamNews tells when an application opens a stream. Without it the first
// second of a new voice would be lost until the next look.
func streamNews(ctx context.Context) <-chan struct{} {
	news := make(chan struct{}, 1)
	cmd := exec.CommandContext(ctx, "pactl", "subscribe")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return news
	}
	go func() {
		scan := bufio.NewScanner(out)
		for scan.Scan() {
			if strings.Contains(scan.Text(), "'new' on sink-input") {
				select {
				case news <- struct{}{}:
				default:
				}
			}
		}
		_ = cmd.Wait()
	}()
	return news
}

// feed holds the audio of one source until the mixer takes it.
type feed struct {
	mu   sync.Mutex
	pcm  []int16
	done bool
	stop func()
}

func (f *feed) take(n int) []int16 {
	f.mu.Lock()
	defer f.mu.Unlock()
	n = min(n, len(f.pcm))
	out := slices.Clone(f.pcm[:n])
	f.pcm = f.pcm[n:]
	return out
}

func (f *feed) ended() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.done && len(f.pcm) == 0
}

var openFeed = func(ctx context.Context, args ...string) (*feed, error) {
	ctx, cancel := context.WithCancel(ctx)
	base := []string{"--raw", "--format=s16le", "--rate=" + strconv.Itoa(escutaRate), "--channels=1", "--latency-msec=100", "--client-name=Murilinho Escuta"}
	cmd := exec.CommandContext(ctx, "parec", append(base, args...)...)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return nil, errors.New("não consegui abrir o áudio com o parec")
	}
	f := &feed{stop: cancel}
	go func() {
		defer cancel()
		buf := make([]byte, 6400)
		rest := 0
		for {
			n, err := out.Read(buf[rest:])
			n += rest
			pcm := make([]int16, n/2)
			for i := range pcm {
				pcm[i] = int16(binary.LittleEndian.Uint16(buf[2*i:]))
			}
			rest = copy(buf, buf[n/2*2:n])
			f.mu.Lock()
			f.pcm = append(f.pcm, pcm...)
			f.mu.Unlock()
			if err != nil {
				break
			}
		}
		_ = cmd.Wait()
		f.mu.Lock()
		f.done = true
		f.mu.Unlock()
	}()
	return f, nil
}

// mix adds the sources of a track. A source with nothing to say is silence.
func mix(feeds []*feed, n int) []int16 {
	sum := make([]int32, n)
	for _, f := range feeds {
		for i, v := range f.take(n) {
			sum[i] += int32(v)
		}
	}
	out := make([]int16, n)
	for i, v := range sum {
		out[i] = int16(max(-32768, min(32767, v)))
	}
	return out
}

type asrWord struct {
	Text  string  `json:"text"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Join  bool    `json:"join"`
}

type asrReply struct {
	Track  int  `json:"track"`
	Final  bool `json:"final"`
	Events []struct {
		Type  string    `json:"type"`
		Words []asrWord `json:"words"`
		Open  []asrWord `json:"open"`
		Tail  []asrWord `json:"tail"`
	} `json:"events"`
}

func joinWords(words []asrWord) string {
	out := ""
	for _, w := range words {
		if out != "" && !w.Join {
			out += " "
		}
		out += w.Text
	}
	return out
}

// transcriber is the process that turns audio into words.
type transcriber struct {
	in      io.WriteCloser
	replies chan asrReply
	wait    func() error
}

func startTranscriber(ctx context.Context, engine, language, terms string) (*transcriber, error) {
	cmd := exec.CommandContext(ctx, filepath.Join(engine, "escuta-asr"), filepath.Join(engine, "en-es-it-pt.tzf"), filepath.Join(engine, "silero_vad.onnx"), language, terms)
	// Ctrl+C in the terminal ends the recording, not the transcription of it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	var problem strings.Builder
	cmd.Stderr = &problem
	if err = cmd.Start(); err != nil {
		return nil, errors.New("o transcritor não está instalado. Rode murilinho escuta install")
	}
	scan := bufio.NewScanner(out)
	scan.Buffer(make([]byte, 65536), 16<<20)
	if !scan.Scan() || !strings.Contains(scan.Text(), `"ready"`) {
		_ = cmd.Wait()
		return nil, errors.New("o transcritor não abriu: " + safeText(problem.String(), 200))
	}
	t := &transcriber{in: in, replies: make(chan asrReply, 256), wait: cmd.Wait}
	go func() {
		defer close(t.replies)
		for scan.Scan() {
			var r asrReply
			if json.Unmarshal(scan.Bytes(), &r) == nil {
				t.replies <- r
			}
		}
	}()
	return t, nil
}

// send delivers audio. No audio at all ends the track.
func (t *transcriber) send(track int, pcm []int16) error {
	b := make([]byte, 5+2*len(pcm))
	b[0] = byte(track)
	binary.LittleEndian.PutUint32(b[1:], uint32(len(pcm)))
	for i, v := range pcm {
		binary.LittleEndian.PutUint16(b[5+2*i:], uint16(v))
	}
	_, err := t.in.Write(b)
	return err
}

var escutaTracks = []string{trackApp, trackMic}

const (
	escutaLimit  = 2 * time.Hour
	escutaQuiet  = 2 * time.Minute  // without any stream of the application
	escutaClosed = 15 * time.Second // the same, once its processes are gone
	escutaDelay  = 300 * time.Millisecond
	escutaPiece  = 15 * escutaRate
	escutaWords  = 28 // words, so a long speech stays easy to check
)

// capture records one call. Everything about the recording happens in run.
type capture struct {
	archive *escutaArchive
	rec     escutaRecording
	asr     *transcriber
	app     string
	mic     bool
	streams func(context.Context) ([]soundStream, error)
	news    func(context.Context) <-chan struct{}
	alive   func(pid int) bool
	say     func(line, partial string)
	phase   func(string)

	feeds   [2]map[int]*feed
	base    float64 // seconds recorded before the current stretch
	sent    [2]int
	pending [2][]int16
	pids    map[int]bool
	heard   time.Time
}

type escutaCommand int

const (
	escutaToggle escutaCommand = iota
	escutaFinish
)

func (c *capture) active() []int {
	if c.mic {
		return []int{0, 1}
	}
	return []int{0}
}

// listen opens the streams that the application has now.
func (c *capture) listen(ctx context.Context) error {
	list, err := c.streams(ctx)
	if err != nil {
		return err
	}
	for _, s := range list {
		if s.name() != c.app {
			continue
		}
		c.heard = time.Now()
		if s.pid > 0 {
			c.pids[s.pid] = true
		}
		if c.feeds[0][s.index] == nil {
			f, err := openFeed(ctx, "--monitor-stream="+strconv.Itoa(s.index))
			if err != nil {
				return err
			}
			c.feeds[0][s.index] = f
		}
	}
	for index, f := range c.feeds[0] {
		if f.ended() {
			delete(c.feeds[0], index)
		}
	}
	return nil
}

func (c *capture) gone() bool {
	if len(c.pids) == 0 {
		return false
	}
	for pid := range c.pids {
		if c.alive(pid) {
			return false
		}
	}
	return true
}

func (c *capture) hear(r asrReply) {
	if r.Track < 0 || r.Track >= len(escutaTracks) {
		return
	}
	for _, e := range r.Events {
		switch e.Type {
		case "partial":
			c.say("", joinWords(append(slices.Clone(e.Open), e.Tail...)))
		case "commit":
			for words := range slices.Chunk(e.Words, escutaWords) {
				p := newPhrase(escutaTracks[r.Track], c.base, words)
				c.rec.Phrases = append(c.rec.Phrases, p)
				c.say(p.line(), "")
			}
		}
	}
}

func newPhrase(track string, base float64, words []asrWord) escutaPhrase {
	return escutaPhrase{ID: newEscutaID(), Track: track, Start: base + words[0].Start, End: base + words[len(words)-1].End, Text: joinWords(words)}
}

// push sends audio to the transcriber and keeps it until the next checkpoint.
func (c *capture) push(track int, pcm []int16) error {
	c.sent[track] += len(pcm)
	c.pending[track] = append(c.pending[track], pcm...)
	for len(pcm) > 0 {
		n := min(len(pcm), escutaRate)
		if err := c.asr.send(track, pcm[:n]); err != nil {
			return errors.New("o transcritor parou no meio da gravação")
		}
		pcm = pcm[n:]
	}
	if len(c.pending[track]) >= escutaPiece {
		return c.checkpoint(track)
	}
	return nil
}

func (c *capture) checkpoint(track int) error {
	pcm := c.pending[track]
	if len(pcm) == 0 {
		return nil
	}
	if err := c.archive.store(pcm, len(c.rec.Chunks)); err != nil {
		return err
	}
	start := c.base + float64(c.sent[track]-len(pcm))/escutaRate
	c.rec.Chunks = append(c.rec.Chunks, escutaChunk{Track: escutaTracks[track], Start: start, Samples: len(pcm)})
	c.pending[track] = nil
	return c.archive.save(c.rec)
}

// stretch records until the owner pauses, or the call ends.
func (c *capture) stretch(ctx context.Context, commands <-chan escutaCommand, left time.Duration) (finish bool, why string, err error) {
	live, stop := context.WithCancel(ctx)
	defer stop()
	c.feeds = [2]map[int]*feed{{}, {}}
	c.sent = [2]int{}
	c.heard = time.Now()
	if err = c.listen(live); err != nil {
		return true, "", err
	}
	if c.mic {
		f, err := openFeed(live, "--device=@DEFAULT_SOURCE@")
		if err != nil {
			return true, "", err
		}
		c.feeds[1][0] = f
	}
	news := c.news(live)
	began := time.Now()
	c.phase("recording")
	beat := time.NewTicker(100 * time.Millisecond)
	defer beat.Stop()
	look := time.NewTicker(time.Second)
	defer look.Stop()
	for why == "" && err == nil {
		select {
		case <-ctx.Done():
			finish, why = true, "interrompida"
		case cmd := <-commands:
			finish, why = cmd == escutaFinish, "parada"
		case r, ok := <-c.asr.replies:
			if !ok {
				err = errors.New("o transcritor parou no meio da gravação")
				break
			}
			c.hear(r)
		case <-beat.C:
			want := int((time.Since(began) - escutaDelay).Seconds() * escutaRate)
			for _, t := range c.active() {
				if n := want - c.sent[t]; n > 0 && err == nil {
					err = c.push(t, mix(values(c.feeds[t]), min(n, 2*escutaRate)))
				}
			}
		case <-news:
			err = c.listen(live)
		case <-look.C:
			c.phase("recording")
			err = c.listen(live)
			switch {
			// A browser may restart only its sound process.
			case c.gone() && time.Since(c.heard) > escutaClosed:
				finish, why = true, "o aplicativo fechou"
			case time.Since(c.heard) > escutaQuiet:
				finish, why = true, "o aplicativo está sem som há dois minutos"
			case time.Since(began) > left:
				finish, why = true, "a gravação chegou a duas horas"
			}
		}
	}
	// The mixer runs a little late on purpose. The last words are in that gap.
	time.Sleep(escutaDelay)
	want := int((time.Since(began) - escutaDelay).Seconds() * escutaRate)
	for _, t := range c.active() {
		if n := want - c.sent[t]; n > 0 && err == nil {
			err = c.push(t, mix(values(c.feeds[t]), n))
		}
	}
	return finish || err != nil, why, err
}

func values(m map[int]*feed) (out []*feed) {
	for _, f := range m {
		out = append(out, f)
	}
	return out
}

// settle waits for the last words of a stretch and saves it.
func (c *capture) settle() error {
	longest := 0
	waiting := 0
	for _, t := range c.active() {
		longest = max(longest, c.sent[t])
		if c.sent[t] > 0 {
			waiting++
			if err := c.asr.send(t, nil); err != nil {
				return errors.New("o transcritor parou antes de terminar")
			}
		}
	}
	limit := time.After(2 * time.Minute)
	for waiting > 0 {
		select {
		case r, ok := <-c.asr.replies:
			if !ok {
				return errors.New("o transcritor parou antes de terminar")
			}
			c.hear(r)
			if r.Final {
				waiting--
			}
		case <-limit:
			return errors.New("o transcritor demorou demais para terminar")
		}
	}
	for _, t := range c.active() {
		if err := c.checkpoint(t); err != nil {
			return err
		}
	}
	c.base += float64(longest) / escutaRate
	return c.archive.save(c.rec)
}

// run records until the end. What was heard is saved even when it fails.
func (c *capture) run(ctx context.Context, commands <-chan escutaCommand) (why string, err error) {
	c.pids = map[int]bool{}
	defer c.phase("idle")
	left := escutaLimit
	for {
		began := time.Now()
		var finish bool
		finish, why, err = c.stretch(ctx, commands, left)
		left -= time.Since(began)
		c.phase("finishing")
		settled := c.settle()
		if err == nil {
			err = settled
		} else {
			// The audio already captured is worth more than the transcript.
			for _, t := range c.active() {
				_ = c.checkpoint(t)
			}
		}
		if finish || err != nil {
			c.rec.Closed = err == nil
			if e := c.archive.save(c.rec); err == nil {
				err = e
			}
			_ = c.asr.in.Close()
			_ = c.asr.wait()
			return why, err
		}
		c.phase("paused")
		c.say("-- Pausado. Nada está sendo gravado. Enter continua, fim encerra. --", "")
		for paused := true; paused; {
			select {
			case cmd := <-commands:
				if cmd == escutaFinish {
					c.rec.Closed = true
					_ = c.asr.in.Close()
					_ = c.asr.wait()
					return "parada", c.archive.save(c.rec)
				}
				paused = false
			case <-time.After(2 * time.Second):
				c.phase("paused")
			case <-ctx.Done():
				c.rec.Closed = true
				_ = c.asr.in.Close()
				return "interrompida", c.archive.save(c.rec)
			}
		}
		c.say("-- Gravando de novo. --", "")
	}
}

func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
