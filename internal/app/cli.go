package app

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"murilinho/internal/approval"
	"murilinho/internal/automation"
	"murilinho/internal/base"
	"murilinho/internal/engine"
	"murilinho/internal/escuta"
	"murilinho/internal/event"
	"murilinho/internal/gate"
	"murilinho/internal/history"
	"murilinho/internal/message"
	"murilinho/internal/models"
	"murilinho/internal/panel"
	"murilinho/internal/release"
	"murilinho/internal/room"
	"murilinho/internal/slack"
	"murilinho/internal/store"
	"murilinho/internal/upgrade"

	"golang.org/x/term"
)

const usage = `Murilinho · assistente pessoal no Slack e no painel

O perfil fica em ~/.murilinho. Para usar outra pasta, defina MURILINHO_HOME.
  version                versão e formato do perfil
  update status | auto | manual | channel beta | channel stable
  upgrade | rollback     agendar troca com o controlador ativo
  setup [panel|slack]    criar o perfil, só com o painel ou com o Slack
  escuta install         instalar o transcritor de chamadas. No Linux, veja escuta help
  app status | update    escopos do app do Slack
  start | serve          iniciar em segundo plano ou neste terminal
  home                   pasta do perfil em uso
  status | audit         fila e consistência do histórico
  report | live          gerar STATUS.md ou acompanhar no terminal
  monitor                endereço do painel
  panel password         criar ou trocar a senha para conversar pelo painel
  engine codex|claude|status     motor dos próximos pedidos
  model list|status|default|NOME   modelo dos próximos pedidos no motor atual
  permission ask|dangerous|admin|status   aprovação de ferramentas
  approval-ttl status|90|1h30m   prazo das aprovações de ferramenta
  gate status|on|off     análise de comandos no modo perigoso
  sites status | liberar DOMÍNIO | tirar DOMÍNIO   páginas que o Claude abre sem perguntar
  parallel N             limite de tarefas
  quota [claude|codex]   cotas e consumo. Também aceita cota status
  backup [status | dir PASTA | keep DIAS]   cópia verificada do banco e tempo do histórico
  economy                uso dos motores
  remote status|start|stop|access
  automation            validar automation.json (comandos agendados e manter acordado)
  drain | stop           finalizar trabalhos antes de encerrar ou interromper
  supervise              verificar o serviço e reiniciar se necessário`

func collectCredentials(root string) error {
	for _, item := range []struct{ name, label string }{{"bot_token", "Token do bot"}, {"token", "Token de usuário"}, {"app_token", "Token do app para Socket Mode (Enter para só polling)"}} {
		path := filepath.Join(root, item.name)
		if _, err := os.Lstat(path); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			if item.name == "app_token" {
				continue
			}
			return errors.New("execute setup em um terminal privado")
		}
		fmt.Fprint(os.Stderr, item.label, " > ")
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return errors.New("leitura interrompida")
		}
		if len(b) == 0 {
			if item.name == "app_token" {
				continue
			}
			return errors.New("credencial ausente")
		}
		err = slack.SaveCredential(root, item.name, b)
		clear(b)
		if err != nil {
			return err
		}
	}
	return nil
}

func startDaemon(root string) error {
	lock, err := upgrade.Lock(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	return launchDaemon(root, bin)
}
func launchDaemon(root, bin string) error {
	if _, err := livePID(root); err == nil {
		return nil
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(root, &fs); err != nil {
		return err
	}
	if uint64(fs.Bavail)*uint64(fs.Bsize) < 256<<20 {
		return errors.New("espaço insuficiente para iniciar")
	}

	log, err := os.OpenFile(filepath.Join(root, "go-engine.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(bin, "serve")
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout = log
	cmd.Stderr = log
	if err = cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ready := 0
	for i := 0; i < 300; i++ {
		select {
		case <-done:
			return errors.New("falha ao iniciar, confira go-engine.log")
		case <-time.After(100 * time.Millisecond):
			if pid, err := livePID(root); err == nil && pid == cmd.Process.Pid {
				ready++
				if ready < 10 {
					continue
				}
				fmt.Println("Controlador Go iniciado")
				return nil
			}
			ready = 0
		}
	}
	return upgrade.ErrStartUnknown
}

// English is the documented terminal form. The Portuguese names stay accepted,
// and the handlers keep working with them.
func nativeArgs(args []string) []string {
	native := map[string]string{"update": "atualização", "upgrade": "atualizar", "engine": "motor", "permission": "permissao", "painel": "panel"}[args[0]]
	if native == "" {
		return args
	}
	out := append([]string{native}, args[1:]...)
	for i, v := range out {
		if t := map[string]string{"channel": "canal", "stable": "estável", "ask": "perguntar", "dangerous": "perigoso", "senha": "password"}[v]; i > 0 && t != "" {
			out[i] = t
		}
	}
	if len(out) == 1 && native == "atualização" {
		out = append(out, "status")
	}
	return out
}
func cli(args []string) error {
	syscall.Umask(0077)
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Println(usage)
		return nil
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if args[0] == "version" && len(args) == 2 && args[1] == "handover" {
		fmt.Println(upgrade.HandoverFormat)
		return nil
	}
	if args[0] == "version" || args[0] == "--version" {
		fmt.Println(release.Version, upgrade.ProfileFormat)
		return nil
	}
	if args[0] == "escuta" {
		return escuta.Run(ctx, args[1:])
	}
	var root string
	var err error
	// The tool server receives its profile as an argument.
	if args[0] != "mcp" {
		if root, err = enterProfile(args[0] == "setup"); err != nil {
			return err
		}
	}
	action := args[0]
	arg := "status"
	if len(args) > 1 {
		arg = args[1]
	}
	if args = nativeArgs(args); len(args) > 1 {
		arg = args[1]
	}
	action = args[0]
	path := filepath.Join(root, "engine.sqlite3")
	switch action {
	case "mcp":
		// Internal: started by the engine for one execution.
		if len(args) != 3 && !(len(args) == 4 && args[3] == message.OnlyWork) {
			return errors.New("uso interno do motor")
		}
		run, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return errors.New("uso interno do motor")
		}
		// Only trims the list of tools. The controller refuses the others.
		_ = event.Load(args[1])
		db, err := store.Open(args[1], false)
		if err != nil {
			return err
		}
		defer db.Close()
		return message.Serve(ctx, db, run, len(args) == 4, os.Stdin, os.Stdout)
	case "home":
		fmt.Println(root)
		return nil
	case "automation":
		return automation.Status(root)
	case "adopt":
		return enrollLegacy(ctx, root, args[1:])
	case "live", "acompanhar", "report", "relatorio":
		return operatorReport(ctx, root, action == "live" || action == "acompanhar")
	case "setup":
		if base.Exists("go.mod") || base.Exists("AGENTS.md") || (base.Exists("engine.sqlite3") && !base.Exists("identity.json")) {
			return errors.New("use uma pasta de perfil privada, separada do código e do banco legado")
		}
		if base.Exists("engine.enabled") || base.Exists("engine.pid") {
			return errors.New("perfil legado exige migração auditada")
		}
		lock, err := acquireConsumer(root)
		if err != nil {
			return err
		}
		defer lock.Close()
		only, err := panelSetup(root, args[1:])
		if err != nil {
			return err
		}
		if only {
			return finishPanelSetup(root)
		}
		if err = slack.GuideApp(ctx, root); err != nil {
			return err
		}
		if err = collectCredentials(root); err != nil {
			return err
		}
		return setup(ctx, root)
	case "app":
		if base.Exists("identity.json") && event.Load(root) == nil && event.PanelOnly() {
			return errors.New("este perfil não usa o Slack. Para conectar, rode setup slack")
		}
		return slack.AppCommand(ctx, root, arg)
	case "status", "audit":
		if action == "status" {
			if _, err = livePID(root); err == nil {
				fmt.Println("Controlador Go ativo")
			} else {
				fmt.Println("Controlador Go inativo · perfil", root)
			}
			if db, err := store.OpenReadOnly(path); err == nil {
				if text := retiringText(db, root); text != "" {
					fmt.Println(text)
				}
				db.Close()
			}
		}
		return inspect(action, path)
	case "remoto", "remote":
		if err = event.Load(root); err != nil {
			return err
		}
		if localized := map[string]string{"ligar": "start", "desligar": "stop", "acesso": "access", "senha": "access", "parar": "stop"}[arg]; localized != "" {
			arg = localized
		}
		return remoteAccess(root).Command(ctx, arg)
	case "start", "supervise":
		if err = event.Load(root); err != nil {
			return err
		}
		if action == "supervise" && base.Exists("supervision.disabled") {
			return nil
		}
		if action == "start" && base.Exists("supervision.disabled") {
			if err = os.Remove("supervision.disabled"); err != nil {
				return err
			}
		}
		if err = startDaemon(root); err != nil {
			return err
		}
		if action == "supervise" {
			return operatorReport(ctx, root, false)
		}
		return nil
	case "stop", "drain":
		pid, err := livePID(root)
		old := retiring(root)
		if err != nil && len(old) == 0 {
			return err
		}
		if err := os.WriteFile("supervision.disabled", nil, 0600); err != nil {
			return err
		}
		sig := syscall.SIGUSR1
		if action == "stop" {
			sig = syscall.SIGTERM
			// The previous version is already draining. Only a stop reaches it.
			for _, p := range old {
				_ = syscall.Kill(p, sig)
			}
		}
		if err != nil {
			return nil // only the previous version was up
		}
		if err = syscall.Kill(pid, sig); err != nil {
			return err
		}
		if base.Exists("remote.enabled") {
			return remoteAccess(root).Command(ctx, "stop")
		}
		return nil
	}
	if err = event.Load(root); err != nil {
		return err
	}
	db, err := store.Open(root, false)
	if err != nil {
		return err
	}
	defer db.Close()
	s := slack.Client{Root: root}
	switch action {
	case "atualização", "atualizacao", "atualizar", "rollback":
		return store.Tx(db, func(tx *sql.Tx) error {
			msg, e := updateCommand(tx, root, strings.Join(args, " "))
			if e == nil {
				fmt.Println(msg)
			}
			return e
		})
	case "serve":
		if base.Exists("engine.enabled") && !base.Exists("go.enabled") {
			return errors.New("troca do consumidor ainda não ativada")
		}
		if err = validateIdentity(ctx, root, db); err != nil {
			return err
		}
		r := Runtime{Root: root, DB: db, History: history.Loader(s), Execute: engine.Run, Reset: engine.CodexReset}
		err := r.serve(ctx, true)
		var u *upgrade.Replacement
		if errors.As(err, &u) {
			return r.updater().Activate(u)
		}
		return err
	case "backup":
		reply, err := store.BackupCommand(ctx, db, args[1:])
		if err == nil {
			fmt.Println(reply)
		}
		return err
	case "dm-context":
		return dmContext(ctx, db, s, args[1:])
	case "panel":
		if arg != "password" {
			return errors.New("use panel password")
		}
		return panelPasswordCLI(db)
	case "monitor":
		var port int
		if err = db.QueryRow("SELECT coalesce((SELECT value FROM config WHERE key='monitor_port'),8765)").Scan(&port); err == nil {
			fmt.Printf("http://127.0.0.1:%d\n", port)
		}
		return err
	case "model":
		body, err := models.CLI(ctx, db, strings.ToLower(arg), engine.ListModels)
		if err == nil {
			fmt.Println(body)
		}
		return err
	case "claude-statusline":
		return importStatusLine(db, os.Stdin)
	case "cota":
		if arg != "status" || len(args) > 3 {
			return errors.New("use cota status [claude|codex]")
		}
		arg = ""
		if len(args) == 3 {
			arg = args[2]
		}
		fallthrough
	case "quota":
		if len(args) == 1 || arg == "status" {
			arg = ""
		}
		body, err := quotaStatus(ctx, db, root, strings.ToLower(arg), engine.ReadLimits)
		if err == nil {
			fmt.Println(body)
		}
		return err
	case "motor", "economy", "parallel", "steering", "permissao", "permissão", "approval-ttl", "gate", "sites":
		return store.Tx(db, func(tx *sql.Tx) error {
			if action == "gate" {
				m := gate.SwitchCmd.FindStringSubmatch(strings.TrimSpace("gate " + strings.ToLower(arg)))
				if m == nil {
					return errors.New("use status, on ou off")
				}
				reply, err := gate.Switch(tx, m[1])
				if err == nil {
					fmt.Println(reply)
				}
				return err
			}
			if action == "sites" {
				m := gate.SitesCmd.FindStringSubmatch(strings.ToLower(strings.Join(args, " ")))
				if m == nil {
					return errors.New("use sites status, sites liberar DOMÍNIO ou sites tirar DOMÍNIO")
				}
				reply, err := gate.SetSites(tx, m)
				if err == nil {
					fmt.Println(reply)
				}
				return err
			}
			if action == "approval-ttl" {
				m := approval.TTLCmd.FindStringSubmatch("prazo " + strings.ToLower(arg))
				if m == nil {
					return errors.New("use status, minutos ou um intervalo, como 90 ou 1h30m")
				}
				reply, err := approval.SetTTL(tx, m[1])
				if err == nil {
					fmt.Println(reply)
				}
				return err
			}
			if action == "motor" {
				if arg != "status" {
					if arg != "codex" && arg != "claude" {
						return errors.New("motor inválido")
					}
					if _, err := tx.Exec("INSERT OR REPLACE INTO config VALUES('motor',?)", arg); err != nil {
						return err
					}
				}
				fmt.Println("Motor ativo:", store.Conf(tx, "motor", "codex"))
				return nil
			}
			if action == "permissao" || action == "permissão" {
				m := gate.ModeCmd.FindStringSubmatch(strings.TrimSpace("permissao " + arg))
				if m == nil {
					return errors.New("use ask, dangerous, admin ou status")
				}
				reply, err := gate.SetMode(tx, m[1])
				if err == nil {
					fmt.Println(reply)
				}
				return err
			}
			if action == "parallel" {
				v, err := strconv.Atoi(arg)
				if err != nil || v < 1 || v > panel.MaxWorkers {
					return errors.New("use um número inteiro positivo de workers")
				}
			}
			text := map[string]string{"economy": "economia status", "parallel": "paralelo " + arg, "steering": "steering " + arg}[action]
			reply, err := command(tx, 0, Event{"kind": "request", "user": event.Owner, "channel": event.BotDM, "text": strings.TrimSpace(text)})
			if err != nil {
				return err
			}
			if reply == "" {
				return errors.New("comando inválido")
			}
			fmt.Println(reply)
			return nil
		})
	}
	return errors.New(usage)
}

// panelSetup chooses between the panel alone and Slack. A profile that already
// has credentials of Slack is never asked.
func panelSetup(root string, args []string) (bool, error) {
	if len(args) > 1 || len(args) == 1 && !base.In(args[0], "panel", "slack") {
		return false, errors.New("use setup, setup panel ou setup slack")
	}
	if len(args) == 1 {
		return args[0] == "panel", nil
	}
	if base.Exists(filepath.Join(root, "bot_token")) || !term.IsTerminal(int(os.Stdin.Fd())) {
		return false, nil
	}
	if base.Exists(filepath.Join(root, "identity.json")) {
		if err := event.Load(root); err != nil || !event.PanelOnly() {
			return false, err
		}
	}
	fmt.Fprintln(os.Stderr, "O Murilinho funciona pelo Slack e pelo painel, ou só pelo painel, no navegador.\nSem o Slack, dá para conectar depois e o histórico continua.")
	answer, err := slack.AskLine(bufio.NewReader(os.Stdin), "Conectar ao Slack agora? [S/n]")
	return base.In(strings.ToLower(answer), "n", "nao", "não"), err
}

// finishPanelSetup creates the profile and the password, without which nobody
// talks to the bot.
func finishPanelSetup(root string) error {
	if err := setupPanel(root); err != nil {
		return err
	}
	fmt.Println("Perfil criado, sem o Slack. Personalize", filepath.Join(root, "PERSONA.md"))
	db, err := store.Open(root, false)
	if err != nil {
		return err
	}
	defer db.Close()
	if room.New(db, db).Ready() {
		return nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Println("Falta a senha para conversar. Rode panel password em um terminal.")
		return nil
	}
	fmt.Println("Crie a senha para conversar com o bot pelo painel.")
	for range 3 {
		if err = panelPasswordCLI(db); err == nil {
			return nil
		}
		fmt.Fprintln(os.Stderr, err)
	}
	return errors.New("a senha não foi criada. Rode panel password quando quiser")
}

// panelPasswordCLI needs a person at the terminal: whoever knows the password
// gives orders as the owner.
func panelPasswordCLI(db *sql.DB) error {
	in := int(os.Stdin.Fd())
	if !term.IsTerminal(in) {
		return errors.New("rode este comando você mesmo, em um terminal")
	}
	read := func(label string) (string, error) {
		fmt.Fprint(os.Stderr, label)
		b, err := term.ReadPassword(in)
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	first, err := read("Nova senha do painel (10 caracteres ou mais) > ")
	if err != nil {
		return errors.New("leitura interrompida")
	}
	again, err := read("Repita > ")
	if err != nil {
		return errors.New("leitura interrompida")
	}
	if first != again {
		return errors.New("as senhas não são iguais. Nada mudou")
	}
	if err = room.SetPassword(db, first); err != nil {
		return err
	}
	fmt.Println("Senha criada. Entre em Conversas, no painel. Quem já estava dentro precisa entrar de novo.")
	return nil
}
