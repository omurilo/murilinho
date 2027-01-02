package slack

import (
	"regexp"
	"strings"

	"murilinho/internal/base"
)

// MessageTS is the form of the time that identifies a message.
var MessageTS = regexp.MustCompile(`^[0-9]{9,11}\.[0-9]{6}$`)

// PersonName is the name to show for a user of Slack.
func PersonName(u base.Object) string {
	p := base.Map(u["profile"])
	for _, v := range []string{p.Str("real_name"), u.Str("real_name"), p.Str("display_name"), u.Str("name")} {
		if v = strings.Join(strings.Fields(v), " "); v != "" {
			return v
		}
	}
	return ""
}

var plainAccents = strings.NewReplacer("á", "a", "à", "a", "â", "a", "ã", "a", "ä", "a", "é", "e", "ê", "e", "è", "e", "í", "i", "ó", "o", "ô", "o", "õ", "o", "ö", "o", "ú", "u", "ü", "u", "ç", "c", "ñ", "n")

// Plain is a text without accents or capitals, to compare names.
func Plain(s string) string { return plainAccents.Replace(strings.ToLower(s)) }

// FullTS is a time of Slack with every digit, as buttons and links carry it.
var FullTS = regexp.MustCompile(`^[0-9]{10}\.[0-9]{6}$`)
