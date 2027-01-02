package event

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Who is who in this profile. The values come from identity.json and do not
// change while the program runs.
var (
	Owner   = "UOWNER" // the person the bot works for
	BotUser = "UBOT"
	BotName = "Murilinho"
	BotDM   = "DBOTDM" // between the owner and the bot
	SelfDM  = "DSELF"  // of the owner with themself
	AppID   string
	Team    string

	// Mention finds the bot in a text. LeadingMention finds anyone at its start.
	Mention        = regexp.MustCompile("<@UBOT([|][^>]+)?>")
	LeadingMention = regexp.MustCompile("^<@[^>]+> *")
)

// Identity is the content of identity.json.
type Identity struct{ Owner, Bot, DM, Self, Team, App, Name string }

// SlackID is the form of the id of a person, a channel or a workspace.
var SlackID = regexp.MustCompile("^[A-Z][A-Z0-9]+$")

// Install puts the identity in use. It refuses an incomplete one.
func (i Identity) Install() error {
	for _, v := range []string{i.Owner, i.Bot, i.DM, i.Team} {
		if !SlackID.MatchString(v) {
			return errors.New("identidade Slack inválida")
		}
	}
	if i.Owner == i.Bot || !strings.HasPrefix(i.DM, "D") {
		return errors.New("identidade Slack inconsistente")
	}
	Owner, BotUser, BotDM, SelfDM, AppID, BotName = i.Owner, i.Bot, i.DM, i.Self, i.App, i.Name
	Team = i.Team
	Mention = regexp.MustCompile("<@" + BotUser + "([|][^>]+)?>")
	return nil
}

// Load reads and installs the identity of a profile.
func Load(root string) error {
	data, err := os.ReadFile(filepath.Join(root, "identity.json"))
	if err != nil {
		return errors.New("execute setup neste perfil")
	}
	var id Identity
	if json.Unmarshal(data, &id) != nil {
		return errors.New("perfil inválido")
	}
	return id.Install()
}
