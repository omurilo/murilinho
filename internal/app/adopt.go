package app

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"

	"murilinho/internal/base"
	"murilinho/internal/event"
	"murilinho/internal/slack"
	"murilinho/internal/store"
)

// Enroll the existing controller during the authorized run. No service is
// started or stopped here. The production consumer lock stays with its owner.
func legacyOwner(db *sql.DB, job, run string) (string, string, error) {
	var uid, dm, proposal string
	err := db.QueryRow(`SELECT a.actor,json_extract(j.event,'$.channel'),a.proposal
 FROM task_authorizations a JOIN jobs j ON j.id=a.job_id
 JOIN job_runs r ON r.id=a.consumed_run_id AND r.job_id=j.id
 WHERE j.id=? AND r.id=? AND r.finished IS NULL AND j.status='running' AND j.kind='request'
 AND json_extract(j.event,'$.user')=a.actor AND a.scope='murilinho_config'
 AND a.status='consumed' AND a.expires_at>? AND a.decided_at IS NOT NULL
 AND EXISTS(SELECT 1 FROM authorization_audit WHERE job_id=j.id AND authorization_id=a.id AND action='grant')`, job, run, store.Now()).Scan(&uid, &dm, &proposal)
	if err != nil || !strings.HasPrefix(proposal, "Migrar controlador para Go v1-rc1. ") || !strings.HasPrefix(dm, "D") || !event.SlackID.MatchString(uid) {
		return "", "", errors.New("migração sem autorização vinculada à execução ativa")
	}
	return uid, dm, nil
}
func enrollLegacy(ctx context.Context, root string, args []string) error {
	if len(args) != 2 || !base.Exists(filepath.Join(root, "engine.enabled")) || base.Exists(filepath.Join(root, "go.enabled")) || base.Exists(filepath.Join(root, "identity.json")) {
		return errors.New("perfil não elegível para migração")
	}
	db, err := store.OpenReadOnly(filepath.Join(root, "engine.sqlite3"))
	if err != nil {
		return err
	}
	defer db.Close()
	uid, dm, err := legacyOwner(db, args[0], args[1])
	if err != nil {
		return err
	}
	s := slack.Client{Root: root}
	u, err := s.UserRead(ctx, "auth.test", nil)
	if err != nil || u.Str("user_id") != uid {
		return errors.New("proprietário incompatível")
	}
	d, err := s.Call(ctx, "conversations.open", Event{"users": uid})
	if err != nil || obj(d["channel"]).Str("id") != dm {
		return errors.New("DM do bot incompatível")
	}
	if _, _, err = legacyOwner(db, args[0], args[1]); err != nil {
		return err
	}
	return setupWith(ctx, root, s)
}
