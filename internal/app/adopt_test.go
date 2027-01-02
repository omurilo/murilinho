package app

import (
	"testing"

	"murilinho/internal/event"
)

func TestAdoptionScope(t *testing.T) {
	db, _, _ := panelFixture(t)
	for _, q := range []string{
		"UPDATE jobs SET status='running' WHERE id=1",
		"INSERT INTO job_runs(id,job_id,worker,started,heartbeat,stage) VALUES(3,1,0,1,1,'running')",
		"INSERT INTO task_authorizations(id,job_id,actor,scope,proposal,status,created,expires_at,decided_at,consumed_run_id,source) SELECT 4,1,json_extract(event,'$.user'),'murilinho_config','Somente testes','consumed',1,4102444800,2,3,'slack' FROM jobs",
		"INSERT INTO authorization_audit(job_id,authorization_id,actor,action,source,at) SELECT 1,4,actor,'grant','slack',2 FROM task_authorizations",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	check := func(run string, ok bool) {
		t.Helper()
		u, d, err := legacyOwner(db, "1", run)
		if (err == nil) != ok || ok && (u != event.Owner || d != event.BotDM) {
			t.Fatal("invalid authorization result")
		}
	}
	check("3", false)
	if _, err := db.Exec("UPDATE task_authorizations SET proposal='Migrar controlador para Go v1-rc1. Vincular perfil'"); err != nil {
		t.Fatal(err)
	}
	check("3", true)
	check("4", false)
	if _, err := db.Exec("UPDATE job_runs SET finished=3"); err != nil {
		t.Fatal(err)
	}
	check("3", false)
}
