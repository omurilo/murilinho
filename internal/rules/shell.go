package rules

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/engine"
)

type shellWord struct {
	text       string
	glob, bare bool
}

// quietRedirect measures a redirection that only discards or merges output.
// Anything else after '>' is a write.
func quietRedirect(r []rune) int {
	m := quietOutput.FindString(string(r[:min(len(r), 24)]))
	if n := len(m); n > 0 && (n == len(r) || strings.ContainsRune(" \t\n;|&", r[n])) {
		return n
	}
	return 0
}

var quietOutput = regexp.MustCompile(`^>(&[12]|[ \t]*/dev/null)`)

// shellCommands accepts a small literal subset of shell. Expansion, writes,
// background jobs, subshells and escapes are rejected instead of interpreted.
func shellCommands(s string) ([][]shellWord, bool) {
	var out [][]shellWord
	var cmd []shellWord
	var w shellWord
	var quote rune
	started, quoted := false, false
	word := func() {
		if started {
			cmd = append(cmd, w)
		}
		w, started, quoted = shellWord{}, false, false
	}
	end := func() bool {
		word()
		if len(cmd) == 0 {
			return false
		}
		out = append(out, cmd)
		cmd = nil
		return true
	}
	r := []rune(s)
	for i := 0; i < len(r); i++ {
		c := r[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			// An escaped quote, dollar or backslash inside double quotes is literal.
			if quote == '"' && c == '\\' && i+1 < len(r) && strings.ContainsRune("\"\\$`", r[i+1]) {
				i++
				w.text += string(r[i])
				continue
			}
			if quote == '"' && (strings.ContainsRune("$`!", c) || c == '\\' && (i+1 == len(r) || strings.ContainsRune("\"\\\n", r[i+1]))) {
				return nil, false
			}
			w.text += string(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote, started, quoted = c, true, true
		case ' ', '\t':
			word()
		case '\n':
			if word(); len(cmd) > 0 {
				end()
			}
		case ';':
			if !end() {
				return nil, false
			}
		case '|', '&':
			double := i+1 < len(r) && r[i+1] == c
			if c == '&' && !double || !end() {
				return nil, false
			}
			if double {
				i++
			}
		case '>':
			skip := quietRedirect(r[i:])
			if skip == 0 || started && (quoted || w.text != "1" && w.text != "2") {
				return nil, false
			}
			w, started = shellWord{}, false
			i += skip - 1
		case '$', '`', '\\', '<', '(', ')', '{', '}', '#', '!':
			return nil, false
		default:
			if strings.ContainsRune("*?[", c) {
				w.glob = true
			}
			w.text += string(c)
			started = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	word()
	if len(cmd) > 0 {
		out = append(out, cmd)
	}
	return out, len(out) > 0
}

func readOnlyShell(root, dir, raw string) bool {
	if dir == "" || sensitiveCommand.MatchString(raw) {
		return false
	}
	cmds, ok := shellCommands(raw)
	if !ok {
		return false
	}
	moved := false
	for _, cmd := range cmds {
		cmd = unwrap(cmd)
		name := cmd[0].text
		args := make([]string, 0, len(cmd))
		if cmd[0].glob {
			return false
		}
		for _, w := range cmd[1:] {
			// Also inspect values attached to options, such as --file=path.
			if secretPath.MatchString(w.text) || secretPath.MatchString(w.text[strings.LastIndexAny(w.text, "=:")+1:]) {
				return false
			}
			if w.glob && !safeGlob(dir, w.text) {
				return false
			}
			args = append(args, w.text)
		}
		if name == "cd" {
			if len(args) != 1 || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "~") && !strings.HasPrefix(args[0], "~/") {
				return false
			}
			dir, moved = resolve(dir, args[0]), true
			continue
		}
		if self, err := os.Executable(); err == nil && name == self || name == "./murilinho" && !moved && filepath.Clean(dir) == filepath.Clean(root) {
			if !base.In(strings.Join(args, " "), "status", "audit", "version", "remoto status", "permissao status", "motor status", "--help", "help", "remoto --help", "remote status", "permission status", "engine status", "remote --help", "monitor", "automation", "approval-ttl status") {
				return false
			}
			continue
		}
		if name == "./start.sh" && !moved && filepath.Clean(dir) == filepath.Clean(root) && strings.Join(args, " ") == "status" {
			continue
		}
		if !readOnlyProgram(root, dir, name, args) {
			return false
		}
	}
	return true
}

// safeGlob checks what the pattern matches now. A match on a credential asks.
func safeGlob(dir, pattern string) bool {
	if strings.HasPrefix(pattern, "-") {
		return true
	}
	matches, err := filepath.Glob(resolve(dir, pattern))
	if err != nil || len(matches) == 0 {
		return false
	}
	for _, m := range matches {
		if secretPath.MatchString(m) {
			return false
		}
	}
	return true
}

// shellBody returns the script Codex wraps as /bin/zsh -lc '...'. Anything
// that is not exactly one shell, one flag and one quoted script stays as is.
func shellBody(command string) string {
	var words []string
	var w []rune
	started := false
	r := []rune(strings.TrimSpace(command))
	for i := 0; i < len(r); i++ {
		switch c := r[i]; {
		case c == ' ' || c == '\t':
			if started {
				words, w, started = append(words, string(w)), nil, false
			}
		case c == '\'':
			started = true
			for i++; i < len(r) && r[i] != '\''; i++ {
				w = append(w, r[i])
			}
			if i == len(r) {
				return command
			}
		case c == '"':
			started = true
			for i++; i < len(r) && r[i] != '"'; i++ {
				if strings.ContainsRune("$`!", r[i]) {
					return command
				}
				if r[i] == '\\' {
					if i++; i == len(r) || r[i] == '\n' {
						return command
					}
					if !strings.ContainsRune("\"\\$`", r[i]) {
						w = append(w, '\\')
					}
				}
				w = append(w, r[i])
			}
			if i == len(r) {
				return command
			}
		case c == '\\':
			if i++; i == len(r) || r[i] == '\n' {
				return command
			}
			w, started = append(w, r[i]), true
		case strings.ContainsRune("$`;|&<>(){}*?[]#!~\n", c):
			return command
		default:
			w, started = append(w, c), true
		}
	}
	if started {
		words = append(words, string(w))
	}
	if len(words) != 3 || !base.In(words[0], "/bin/zsh", "/bin/bash", "/bin/sh", "zsh", "bash", "sh") || !base.In(words[1], "-lc", "-c") {
		return command
	}
	return words[2]
}

// Command extracts the shell script of an action, for both engines.
func Command(method string, p Event) string {
	switch method {
	case engine.ClaudeTool:
		if p.Str("tool_name") == "Bash" {
			return base.Map(p["input"]).Str("command")
		}
	case engine.CodexCommand:
		return shellBody(p.Str("command"))
	}
	return ""
}
