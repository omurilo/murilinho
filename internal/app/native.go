package app

import (
	"unicode/utf8"

	"murilinho/internal/base"
	"murilinho/internal/rules"
)

// nativeDetails is the title and the content the owner sees before deciding.
// An empty title means the action cannot be shown, so it is refused.
func nativeDetails(method string, p Event) (string, string) {
	if method != messageMethod {
		return rules.Describe(method, p)
	}
	if p.Str("target") == "" || p.Str("text") == "" {
		return "", ""
	}
	label, _ := messageNotice(p)
	raw := base.JSON(p)
	if raw == "" || utf8.RuneCountInString(raw) > rules.TextLimit {
		return "", ""
	}
	return label, raw
}
