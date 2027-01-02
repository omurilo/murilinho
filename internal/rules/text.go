package rules

import (
	"regexp"
	"strings"

	"murilinho/internal/base"
)

var fileText = regexp.MustCompile(`^[^|]*(?:^|[;&]\s*|\s)(?:cat|tee)\s[^|;&]*<<-?\s*(?:'(\w+)'|"(\w+)")[^|;&]*$`)

// searchText is the literal pattern of a search: what it looks for is not what
// it opens. Options that take a file or a value before the pattern stay.
var searchText = regexp.MustCompile(`(\b(?:grep|egrep|rg)(?:[ \t]+-[a-eg-zB-Z]+)*[ \t]+)('[^']*'|"[^"$\x60\\]*")`)

func dropSearchText(command string) string {
	for from := 0; from < len(command); {
		at := searchText.FindStringSubmatchIndex(command[from:])
		if at == nil {
			break
		}
		start, end := from+at[4], from+at[5]
		if strings.Count(command[:start], "\"")%2 == 0 && strings.Count(command[:start], "'")%2 == 0 {
			command = command[:start] + "''" + command[end:]
			end = start + 2
		}
		from = end
	}
	return command
}

// noteText opens a literal text given as a commit message or PR description.
var noteText = regexp.MustCompile(`\s(?:-m|-b|-d|--message|--body|--description)[ =]?"\$\(cat\s+<<-?\s*(?:'(\w+)'|"(\w+)")\s*$`)

// bodyText opens a PR description given on the standard input.
var bodyText = regexp.MustCompile(`^(?:[^|]*[;&]\s*|\s*)(?:gh|glab)\s+(?:pr|mr|issue)\s+(?:create|edit|update|comment|note)\b[^|;&]*\s(?:--body-file|-F)[ =]-\s*<<-?\s*(?:'(\w+)'|"(\w+)")[^;&]*$`)

var anyHeredoc = regexp.MustCompile(`<<-?\s*(?:\\?(\w+)|["'](\w+)["'])`)

// dropFileText removes the body of a literal heredoc that is only written to a
// file. Text fed to an interpreter, or expanded by the shell, stays.
func dropFileText(command string) string {
	return dropSearchText(dropCommitText(dropEditText(dropBodies(dropBodies(dropBodies(command, fileText), noteText), bodyText))))
}

var (
	pythonEdit   = regexp.MustCompile(`\bpython3?\s+(?:-[IBuE]+\s+)*(?:-\s+)?<<-?\s*'(\w+)'`)
	longText     = regexp.MustCompile(`(?s)'''.*?'''|""".*?"""`)
	liveText     = regexp.MustCompile(`(?i)\b(f|rf|fr)('''|""")`)
	pythonImport = regexp.MustCompile(`\b(?:import|from)\s+([\w.]+(?:\s*,\s*[\w.]+)*)`)
	pythonReach  = regexp.MustCompile(`\b(eval|exec|compile|getattr|globals|locals|vars|breakpoint)\s*\(|__|\bmodules\b`)
)

// dropEditText removes the long texts a Python script writes into files, so
// that documentation about a command is not taken for the command.
func dropEditText(command string) string {
	lines := strings.Split(command, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		out = append(out, lines[i])
		m := pythonEdit.FindStringSubmatch(lines[i])
		if m == nil || strings.Count(lines[i], "<<") != 1 {
			continue
		}
		for end := i + 1; end < len(lines); end++ {
			if strings.TrimLeft(lines[end], "\t") == m[1] {
				out = append(out, editCode(strings.Join(lines[i+1:end], "\n")))
				i = end - 1
				break
			}
		}
	}
	return strings.Join(out, "\n")
}

// editCode returns the script without its long texts, or all of it when the
// script could run commands, use the network or evaluate those texts.
func editCode(body string) string {
	if liveText.MatchString(body) || pythonReach.MatchString(longText.ReplaceAllString(body, "''")) {
		return body
	}
	code := longText.ReplaceAllStringFunc(body, func(t string) string {
		// One line may be a path, which is still judged.
		if !strings.Contains(strings.TrimSpace(t[3:len(t)-3]), "\n") {
			return t
		}
		return "''"
	})
	for _, m := range pythonImport.FindAllStringSubmatch(code, -1) {
		for _, name := range strings.Split(m[1], ",") {
			if !base.In(strings.TrimSpace(name), "re", "json", "sys", "io", "pathlib", "textwrap", "collections", "itertools") {
				return body
			}
		}
	}
	return lineText.ReplaceAllStringFunc(code, func(t string) string {
		if strings.Contains(strings.TrimSpace(t[1:len(t)-1]), " ") {
			return "''"
		}
		return t
	})
}

// lineText is a one-line string. With spaces it is prose, not a file name.
var lineText = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'`)

var commitText = regexp.MustCompile(`((?:^|[\n;|&(])\s*(?:git(?:\s+-(?:C\s+|c\s+[\w.]+=)[^\s"']+)*\s+commit\b(?:[^;|&\n"']|'')*\s(?:-[a-zA-Z]*m|--message)|(?:gh|glab)\s+(?:pr|mr|issue)\s+(?:create|edit|update|comment|note)\b(?:\\\n|[^;|&\n"']|'')*\s(?:-[tbdm]|--(?:title|body|description|message)))[ =]?)("(?:[^"\\$\x60]|\\[^\n])*"|'[^']+')`)

// dropCommitText removes literal commit messages. A message with an expansion
// stays, and so does anything that starts inside another quoted text.
func dropCommitText(command string) string {
	for range 12 {
		at := commitText.FindStringSubmatchIndex(command)
		if at == nil || strings.Count(command[:at[0]], "\"")%2 != 0 || strings.Count(command[:at[0]], "'")%2 != 0 {
			break
		}
		command = command[:at[3]] + "''" + command[at[5]:]
	}
	return command
}

func dropBodies(command string, opens *regexp.Regexp) string {
	lines := strings.Split(command, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		out = append(out, lines[i])
		m := opens.FindStringSubmatch(lines[i])
		if m == nil || strings.Count(lines[i], "<<") != 1 {
			continue
		}
		for end := i + 1; end < len(lines); end++ {
			if strings.TrimLeft(lines[end], "\t") == m[1]+m[2] {
				i = end
				break
			}
		}
	}
	return strings.Join(out, "\n")
}
