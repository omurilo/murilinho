package app

import (
	"context"
	"database/sql"

	"murilinho/internal/history"
	"murilinho/internal/panel"
	"murilinho/internal/slack"
)

// panelProgram connects the panel to this program.
func panelProgram(root string) panel.Program {
	return panel.Program{
		Status: func(tx *sql.Tx) (panel.Summary, error) {
			s, err := status(tx)
			return panel.Summary{Motor: s.Motor, Workers: s.Workers, Counts: s.Counts}, err
		},
		Update: updateCommand,
		History: func(ctx context.Context, e Event) ([]Event, error) {
			return history.Load(ctx, slack.Client{Root: root}, e, "")
		},
		PullWatch: func(link string) string {
			if m := watchPR.FindStringSubmatch("acompanhar pr " + link); m != nil {
				return m[1]
			}
			return ""
		},
		TalkWatch: func(link string, whole bool) (string, string) {
			return watchTarget(Event{}, map[bool]string{true: "dm", false: "thread"}[whole], link)
		},
		Follow: registerConversation,
	}
}
