package rules

import (
	"path/filepath"
	"regexp"
	"strings"
)

const callEnd = `([ \t]*(?:2>&1|2>[ \t]*/dev/null)?[ \t]*)($|[;|&\n)>])`

var (
	ownStart = `((?:^|[\n;|&(])[ \t]*)`
	ownDB    = regexp.MustCompile(ownStart + `sqlite3((?:[ \t]+-(?:readonly|header|noheader|json|column|csv|line|list|box|table|markdown))+)[ \t]+["']?([\w./~-]*engine\.sqlite3)["']?((?:[ \t]+(?:"(?:[^"\\$\x60]|\\[$"]|\$\.)*"|'[^']*'|\.tables|\.schema))+)` + callEnd)
	ownQuery = regexp.MustCompile(`(?i)^\s*(select|with|explain|pragma\s+\w+(\(\w+\))?\s*;?\s*$|\.tables|\.schema)\b?`)
	ownWrite = regexp.MustCompile(`(?i)\n\s*\.|\b(attach|vacuum|load_extension|writefile|readfile|fts3_tokenizer|edit)\b`)
	ownArg   = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'[^']*'|\.\w+`)
	ownCall  = regexp.MustCompile(ownStart + `([\w./~-]*/murilinho)[ \t]+(?:dm-context[ \t]+(?:--help|[0-9]+[ \t]+[0-9]+)|status|audit|version|--help|help|monitor|automation|(?:remoto|remote|permissao|permission|motor|engine|gate|approval-ttl|update)[ \t]+status)` + callEnd)
	readCall = regexp.MustCompile(ownStart + `(?:ls|cat|head|tail|wc|stat|file|du|shasum|md5|cmp|diff|strings|grep|egrep)((?:[ \t]+(?:"[^"$\x60]*"|'[^']*'|"?\$\w+[\w./-]*"?|2>&1|2>[ \t]*/dev/null|[^\s;|&()<>"'\x60$]+))+)`)
)

// dropOwnReads removes the calls that only consult the bot itself: its database
// opened read-only and its own status commands. What follows them stays.
func dropOwnReads(root, cwd, text string) string {
	dir := cwd
	if m := leadingCd.FindStringSubmatch(text); m != nil {
		dir = resolve(cwd, m[1])
	}
	if len(anyCd.FindAllString(text, 3)) > 1 {
		return text
	}
	own := func(p, name string) bool { return RealPath(resolve(dir, p)) == filepath.Join(RealPath(root), name) }
	// Each match takes the separator the next one needs, so go over it again.
	for range 8 {
		before := text
		text = ownDB.ReplaceAllStringFunc(text, func(s string) string {
			m := ownDB.FindStringSubmatch(s)
			if !strings.Contains(m[2], "-readonly") || !own(m[3], "engine.sqlite3") || ownWrite.MatchString(m[4]) {
				return s
			}
			for _, a := range ownArg.FindAllString(m[4], -1) {
				if !ownQuery.MatchString(strings.Trim(a, `"'`)) {
					return s
				}
			}
			return m[1] + "own-read" + m[5] + m[6]
		})
		text = ownCall.ReplaceAllStringFunc(text, func(s string) string {
			m := ownCall.FindStringSubmatch(s)
			if !own(m[2], "murilinho") {
				return s
			}
			return m[1] + "own-read" + m[3] + m[4]
		})
		if text == before {
			break
		}
	}
	return text
}

// Files of the profile that hold no credential. Only reading them is free.
var ownPublic = regexp.MustCompile(`^(murilinho(\.previous)?|go-engine\.log|events\.(log|err)|automation\.json|start\.sh|[A-Z_]+\.md)$`)

// Settings that may hold tokens, even when only read.
var closedName = regexp.MustCompile(`\.claude\.json|\.claude/(settings|\.cred)|\.codex/(auth|config)|\.git/config|\.gitconfig`)

// touchesOwn reports whether the command may change the bot's rules, or opens
// a private file of the profile.
func touchesOwn(root, cwd, text string) bool {
	if closedName.MatchString(text) {
		return true
	}
	private := func(f string) bool {
		return protectedPath(root, f) && !ownPublic.MatchString(strings.TrimPrefix(RealPath(f), RealPath(root)+"/"))
	}
	if eachFile(cwd, text, private) {
		return true
	}
	rest := dropSkills(text)
	// A reader inside another command, or one that writes, stays.
	for range 8 {
		before := rest
		rest = readCall.ReplaceAllString(rest, "${1}only-read")
		if rest == before {
			break
		}
	}
	return protectedName.MatchString(rest) || eachFile(cwd, rest, func(f string) bool { return protectedPath(root, f) })
}

var (
	skillPath = regexp.MustCompile(`[^\s"'=:;|&()<>]*\.claude/plugins/[^\s"';|&()<>]*`)
	skillVar  = regexp.MustCompile(`(?:^|[\s;&(])(\w+)=["']?[^\s"'=;|&()<>]*\.claude/plugins/`)
	fileWrite = `(?:>>?[ \t]*|\b(?:tee|cp|mv|rm|ln|touch|chmod|mkdir|rsync|install|unzip|tar|patch|git|sed[ \t]+-i\S*|perl[ \t]+-\S*i\S*)\b[^;|&\n]*)["']?`
)

// dropSkills removes the paths of installed skills from a command that only
// reads or runs them. Changing a skill is changing what the agent does.
func dropSkills(text string) string {
	bodies := len(skillPath.FindAllString(text, -1)) != len(skillPath.FindAllString(dropBodies(text, anyHeredoc), -1))
	if bodies || strings.Contains(text, ".claude/plugins/..") || regexp.MustCompile(fileWrite+`[^\s"']*\.claude/plugins`).MatchString(text) {
		return text
	}
	for _, m := range skillVar.FindAllStringSubmatch(text, -1) {
		if regexp.MustCompile(fileWrite + `\$\{?` + m[1] + `\b`).MatchString(text) {
			return text
		}
	}
	if m := anyCd.FindAllStringSubmatch(text, -1); len(m) > 0 && fileChange.MatchString(text) {
		return text
	}
	return skillPath.ReplaceAllString(text, "skill")
}

var fileChange = regexp.MustCompile(fileWrite + `[\w.]`)
