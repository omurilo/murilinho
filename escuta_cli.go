package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"crypto/ed25519"

	"golang.org/x/term"
)

const escutaUsage = `Murilinho Escuta · transcreve chamadas neste computador

  escuta install            baixar e instalar o transcritor
  escuta record             gravar e transcrever um aplicativo
      --app NOME            aplicativo que está com som
      --mic                 gravar também o microfone, em trilha separada
      --lang pt|en|es|it    idioma da chamada (pt)
      --terms "A, B"        nomes e termos que vão aparecer
  escuta list               sessões, da mais nova para a mais antiga
  escuta show N             texto da sessão
  escuta play N FRASE       ouvir uma frase para conferir
  escuta review N           corrigir o texto no seu editor. O original fica guardado
  escuta export N           TXT assinado, para compartilhar ou anexar na DM do bot
      --request "TEXTO"     incluir um pedido para o bot
      --out ARQUIVO         onde gravar
      --pack ARQUIVO        gravar também a cópia cifrada da sessão
  escuta key                chave pública, para outros conferirem a sua assinatura
  escuta delete N           apagar uma sessão

Só grave com o consentimento de todos.`

var escutaAction = map[string]string{"gravar": "record", "listar": "list", "sessoes": "list", "ver": "show", "ouvir": "play", "revisar": "review", "exportar": "export", "chave": "key", "apagar": "delete", "instalar": "install"}

// escutaDesk is the terminal version of the Escuta.
type escutaDesk struct {
	folder string
	keys   escutaKeys
	in     *bufio.Reader
	out    io.Writer
	tty    bool
}

func escutaCLI(ctx context.Context, args []string) error {
	if len(args) == 0 || panelIn(args[0], "help", "--help") {
		fmt.Println(escutaUsage)
		return nil
	}
	action := args[0]
	if native := escutaAction[action]; native != "" {
		action = native
	}
	if action == "install" {
		if runtime.GOOS == "linux" {
			return installListener(ctx)
		}
		return installEscuta(ctx)
	}
	if runtime.GOOS != "linux" {
		return errors.New("no Mac, abra o app Murilinho Escuta. Estes comandos são do Linux")
	}
	folder, err := escutaFolder()
	if err != nil {
		return err
	}
	d := escutaDesk{folder: folder, keys: newEscutaKeys(folder), in: bufio.NewReader(os.Stdin), out: os.Stdout, tty: term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))}
	if action == "record" {
		return d.record(args[1:])
	}
	return d.manage(ctx, action, args[1:])
}

func (d escutaDesk) ask(question string) string {
	fmt.Fprint(d.out, question)
	line, _ := d.in.ReadString('\n')
	return strings.TrimSpace(line)
}

// engine is where the transcriber was installed.
func (d escutaDesk) engine() string { return filepath.Join(d.folder, "motor") }

func (d escutaDesk) phase(v string) {
	path := filepath.Join(d.folder, "phase")
	_ = os.Remove(path)
	_ = os.WriteFile(path, []byte(v), 0600)
}

func (d escutaDesk) record(args []string) error {
	f := flag.NewFlagSet("escuta record", flag.ContinueOnError)
	app, mic := f.String("app", "", ""), f.Bool("mic", false, "")
	lang, terms := f.String("lang", "pt", ""), f.String("terms", "", "")
	f.Usage = func() { fmt.Fprintln(f.Output(), escutaUsage) }
	if err := f.Parse(args); err != nil {
		return err
	}
	// A recording starts only by the hand of who is at the computer. The panel
	// never starts one, because any local program reaches it.
	if !d.tty {
		return errors.New("grave a partir de um terminal aberto por você")
	}
	if !panelIn(*lang, "pt", "en", "es", "it") {
		return errors.New("idioma disponível: pt, en, es ou it")
	}
	if len(*terms) > 500 {
		return errors.New("use até 500 letras em --terms")
	}
	for _, name := range []string{"pactl", "parec"} {
		if _, err := exec.LookPath(name); err != nil {
			return errors.New("falta o programa " + name + ". Ele vem no pacote pulseaudio-utils")
		}
	}
	if !exists(filepath.Join(d.engine(), "escuta-asr")) {
		return errors.New("o transcritor não está instalado. Rode murilinho escuta install")
	}
	ctx := context.Background()
	name, err := d.choose(ctx, *app)
	if err != nil {
		return err
	}
	fmt.Fprintf(d.out, "\nVou gravar o som de %s", name)
	if *mic {
		fmt.Fprint(d.out, " e o seu microfone")
	}
	fmt.Fprintln(d.out, ". Outras abas e avisos do mesmo aplicativo entram junto.")
	if answer := strings.ToLower(d.ask("Todas as pessoas da chamada sabem e concordam? Digite sim: ")); answer != "sim" {
		return errors.New("nada foi gravado")
	}
	key, err := d.keys.get("archive-v1", true)
	if err != nil {
		return err
	}
	asr, err := startTranscriber(ctx, d.engine(), *lang, *terms)
	if err != nil {
		return err
	}
	archive, err := createEscuta(d.folder, key)
	if err != nil {
		return err
	}
	c := &capture{archive: archive, asr: asr, app: name, mic: *mic, streams: listStreams, news: streamNews, alive: processAlive, phase: d.phase,
		rec: escutaRecording{Created: float64(time.Now().Unix() - escutaEpoch), Source: name}}
	width := 80
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 20 {
		width = w
	}
	c.say = func(line, partial string) {
		if line != "" {
			fmt.Fprintf(d.out, "\r\033[K%s\n", line)
			return
		}
		if r := []rune(partial); len(r) > width-4 {
			partial = "…" + string(r[len(r)-width+5:])
		}
		fmt.Fprintf(d.out, "\r\033[K\033[2m%s\033[0m", partial)
	}
	if err = archive.save(c.rec); err != nil {
		return err
	}
	commands := make(chan escutaCommand)
	go func() {
		for {
			line, err := d.in.ReadString('\n')
			if err != nil || panelIn(strings.ToLower(strings.TrimSpace(line)), "fim", "q", "sair") {
				commands <- escutaFinish
				return
			}
			commands <- escutaToggle
		}
	}()
	stopSignal := make(chan os.Signal, 1)
	notifyStop(stopSignal)
	go func() { <-stopSignal; commands <- escutaFinish }()
	fmt.Fprintln(d.out, "Gravando. Enter pausa, fim encerra. Encerre ao sair da chamada.")
	why, err := c.run(ctx, commands)
	fmt.Fprint(d.out, "\r\033[K")
	if err != nil {
		return fmt.Errorf("%w. O que já tinha sido ouvido está em escuta list", err)
	}
	if why != "" && why != "parada" {
		fmt.Fprintln(d.out, "A gravação terminou porque "+why+".")
	}
	fmt.Fprintf(d.out, "Sessão salva, com %d frases. Confira nomes, números e decisões com escuta review 1.\n", len(c.rec.Phrases))
	return nil
}

func (d escutaDesk) choose(ctx context.Context, want string) (string, error) {
	list, err := listStreams(ctx)
	if err != nil {
		return "", err
	}
	var names []string
	for _, s := range list {
		if !slices.Contains(names, s.name()) {
			names = append(names, s.name())
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		return "", errors.New("nenhum aplicativo está com som agora. Entre na chamada e rode de novo")
	}
	if want != "" {
		for _, n := range names {
			if strings.EqualFold(n, want) {
				return n, nil
			}
		}
		return "", fmt.Errorf("%s não está com som agora. Com som: %s", safeText(want, 60), strings.Join(names, ", "))
	}
	for i, n := range names {
		fmt.Fprintf(d.out, "%d. %s\n", i+1, n)
	}
	n, err := strconv.Atoi(d.ask("Número do aplicativo da chamada: "))
	if err != nil || n < 1 || n > len(names) {
		return "", errors.New("nada foi gravado")
	}
	return names[n-1], nil
}

func (d escutaDesk) manage(ctx context.Context, action string, args []string) error {
	if action == "key" {
		signer, err := d.keys.signer()
		if err != nil {
			return err
		}
		fmt.Fprintln(d.out, base64.StdEncoding.EncodeToString(signer.Public().(ed25519.PublicKey)))
		return nil
	}
	if !panelIn(action, "list", "show", "play", "review", "export", "delete") {
		return errors.New("comando desconhecido. Veja murilinho escuta help")
	}
	key, err := d.keys.get("archive-v1", false)
	if err != nil {
		if action == "list" && !exists(filepath.Join(d.keys.dir, "archive-v1.key")) {
			fmt.Fprintln(d.out, "Nenhuma sessão ainda.")
			return nil
		}
		return err
	}
	ids, list, broken := escutaSessions(d.folder, key)
	if action == "list" {
		for i, r := range list {
			state := "incompleta"
			if r.Closed {
				state = "encerrada"
			}
			if r.Revision != nil {
				state += ", revisada"
			}
			fmt.Fprintf(d.out, "%d. %s · %s · %d frases · %s\n", i+1, r.when().Format("02/01/2006 15:04"), r.Source, len(r.Phrases), state)
		}
		if len(list) == 0 {
			fmt.Fprintln(d.out, "Nenhuma sessão ainda.")
		}
		if broken > 0 {
			fmt.Fprintf(d.out, "%d não abriram com a chave desta instalação.\n", broken)
		}
		return nil
	}
	if len(args) == 0 {
		return errors.New("informe o número da sessão, como em murilinho escuta " + action + " 1")
	}
	n, err := strconv.Atoi(args[0])
	if err != nil || n < 1 || n > len(ids) {
		return errors.New("sessão inexistente. Veja murilinho escuta list")
	}
	archive, err := openEscuta(d.folder, ids[n-1], key)
	if err != nil {
		return err
	}
	rec := list[n-1]
	switch action {
	case "show":
		if rec.Revision != nil {
			fmt.Fprintln(d.out, *rec.Revision)
			return nil
		}
		for i, line := range strings.Split(rec.transcript(), "\n") {
			fmt.Fprintf(d.out, "%3d %s\n", i+1, line)
		}
		return nil
	case "play":
		return d.play(ctx, archive, rec, args[1:])
	case "review":
		return d.review(archive, rec)
	case "export":
		return d.export(archive, args[1:])
	}
	if strings.ToLower(d.ask(fmt.Sprintf("Apagar a sessão de %s, com áudio e texto? Não tem volta. Digite apagar: ", rec.when().Format("02/01/2006 15:04")))) != "apagar" {
		return errors.New("nada foi apagado")
	}
	return os.RemoveAll(archive.dir)
}

func (d escutaDesk) play(ctx context.Context, a *escutaArchive, r escutaRecording, args []string) error {
	ordered := slices.Clone(r.Phrases)
	slices.SortStableFunc(ordered, func(x, y escutaPhrase) int { return int((x.Start - y.Start) * 1000) })
	n := 0
	if len(args) > 0 {
		n, _ = strconv.Atoi(args[0])
	}
	if n < 1 || n > len(ordered) {
		return errors.New("informe o número da frase, como aparece em escuta show")
	}
	pcm, err := a.excerpt(ordered[n-1], r)
	if err != nil {
		return err
	}
	fmt.Fprintln(d.out, ordered[n-1].line())
	cmd := exec.CommandContext(ctx, "paplay", "/dev/stdin")
	cmd.Stdin = bytes.NewReader(wavFile(pcm))
	if cmd.Run() != nil {
		return errors.New("não consegui tocar o áudio com o paplay")
	}
	return nil
}

func (d escutaDesk) review(a *escutaArchive, r escutaRecording) error {
	editor := ""
	for _, v := range []string{os.Getenv("VISUAL"), os.Getenv("EDITOR"), "nano", "vi"} {
		if f := strings.Fields(v); len(f) > 0 {
			if _, err := exec.LookPath(f[0]); err == nil {
				editor = v
				break
			}
		}
	}
	if editor == "" {
		return errors.New("defina o seu editor em EDITOR")
	}
	// The text stays readable only while the editor is open, and in memory when
	// the system has a folder for that.
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if info, err := os.Stat(dir); dir == "" || err != nil || !info.IsDir() {
		dir = d.folder
	}
	tmp, err := os.MkdirTemp(dir, ".escuta-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, "revisao.txt")
	if err = os.WriteFile(path, []byte(r.text()), 0600); err != nil {
		return err
	}
	f := strings.Fields(editor)
	cmd := exec.Command(f[0], append(f[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err = cmd.Run(); err != nil {
		return errors.New("o editor não terminou bem. A revisão não foi salva")
	}
	b, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(b) {
		return errors.New("não consegui ler a revisão")
	}
	text := strings.TrimRight(string(b), "\n")
	if text == r.text() {
		fmt.Fprintln(d.out, "Nada mudou.")
		return nil
	}
	r.Revision = &text
	if err = a.save(r); err == nil {
		fmt.Fprintln(d.out, "Revisão salva. O original foi preservado.")
	}
	return err
}

func (d escutaDesk) export(a *escutaArchive, args []string) error {
	f := flag.NewFlagSet("escuta export", flag.ContinueOnError)
	request, out, pack := f.String("request", "", ""), f.String("out", "", ""), f.String("pack", "", "")
	f.Usage = func() { fmt.Fprintln(f.Output(), escutaUsage) }
	if err := f.Parse(args); err != nil {
		return err
	}
	signer, err := d.keys.signer()
	if err != nil {
		return err
	}
	data, err := a.signed(strings.TrimSpace(*request), signer)
	if err != nil {
		return err
	}
	if *out == "" {
		*out = "transcricao.txt"
		if *request != "" {
			*out = "pedido.txt"
		}
	}
	create := func(path string, fill func(io.Writer) error) error {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if os.IsExist(err) {
			return errors.New(path + " já existe. Escolha outro nome")
		}
		if err != nil {
			return err
		}
		err = fill(file)
		if e := file.Close(); err == nil {
			err = e
		}
		return err
	}
	if err = create(*out, func(w io.Writer) error { _, err := w.Write(data); return err }); err != nil {
		return err
	}
	fmt.Fprintln(d.out, "Gravei "+*out+". O texto é legível: confira quem vai receber.")
	if *request != "" {
		fmt.Fprintln(d.out, "Anexe na DM do bot e escreva o pedido na mensagem. Nada foi enviado.")
	}
	if *pack != "" {
		if err = create(*pack, func(w io.Writer) error { _, _, err := a.snapshot(w); return err }); err == nil {
			fmt.Fprintln(d.out, "Gravei "+*pack+", que só abre com a chave deste computador.")
		}
	}
	return err
}

// listenerFiles is all that the package of the transcriber may bring.
var listenerFiles = map[string]os.FileMode{"escuta-asr": 0700, "en-es-it-pt.tzf": 0600, "silero_vad.onnx": 0600, "TinyASR-LICENSE": 0600}

// installListener downloads the transcriber of this version, signed with the
// key of the releases.
func installListener(ctx context.Context) error {
	if !panelIn(runtime.GOARCH, "amd64", "arm64") {
		return errors.New("não há transcritor para este processador")
	}
	if !releasePattern.MatchString(buildVersion) {
		return errors.New("esta é uma compilação local. Compile o transcritor com escuta/linux/build.sh")
	}
	folder, err := escutaFolder()
	if err != nil {
		return err
	}
	fmt.Println("Baixando o transcritor e os modelos, perto de 35 MB.")
	data, err := downloadSigned(ctx, buildVersion, "murilinho-escuta-linux-"+runtime.GOARCH+".zip", 96<<20)
	if err != nil {
		return err
	}
	if err = placeListener(folder, data); err != nil {
		return err
	}
	fmt.Println("Pronto. Entre na chamada e rode murilinho escuta record.")
	return nil
}

func placeListener(folder string, data []byte) error {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return errors.New("pacote inválido")
	}
	if err = os.MkdirAll(folder, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(folder, ".motor-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	seen := map[string]bool{}
	for _, f := range z.File {
		mode, ok := listenerFiles[f.Name]
		if !ok || seen[f.Name] || !f.Mode().IsRegular() || f.UncompressedSize64 > 128<<20 {
			return errors.New("conteúdo inesperado no pacote do transcritor")
		}
		seen[f.Name] = true
		src, err := f.Open()
		if err != nil {
			return err
		}
		b, err := boundedRead(src, 128<<20)
		src.Close()
		if err == nil {
			err = os.WriteFile(filepath.Join(stage, f.Name), b, mode)
		}
		if err != nil {
			return err
		}
	}
	if len(seen) != len(listenerFiles) {
		return errors.New("pacote incompleto do transcritor")
	}
	target, old := filepath.Join(folder, "motor"), filepath.Join(folder, ".motor-anterior")
	if err = os.RemoveAll(old); err != nil {
		return err
	}
	if exists(target) {
		if err = os.Rename(target, old); err != nil {
			return err
		}
	}
	if err = os.Rename(stage, target); err != nil {
		_ = os.Rename(old, target)
		return err
	}
	return os.RemoveAll(old)
}
