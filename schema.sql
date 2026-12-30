CREATE TABLE IF NOT EXISTS config(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS jobs(
            id INTEGER PRIMARY KEY, event_key TEXT UNIQUE NOT NULL, event TEXT NOT NULL,
            status TEXT NOT NULL DEFAULT 'pending', motor TEXT, response TEXT, error TEXT,
            created REAL NOT NULL, updated REAL NOT NULL, conversation TEXT, kind TEXT, parent_id INTEGER, input_events TEXT, not_before REAL NOT NULL DEFAULT 0, model TEXT);
CREATE TABLE IF NOT EXISTS sessions(
            conversation TEXT NOT NULL, motor TEXT NOT NULL, session_id TEXT NOT NULL, last_ts TEXT NOT NULL DEFAULT '',
            PRIMARY KEY(conversation,motor));
CREATE INDEX IF NOT EXISTS jobs_dispatch ON jobs(status,conversation,id);
CREATE TABLE IF NOT EXISTS engine_pauses(motor TEXT PRIMARY KEY,until_at REAL NOT NULL,known INTEGER NOT NULL,notice_sent INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS job_runs(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,worker INTEGER NOT NULL,
            started REAL NOT NULL,heartbeat REAL NOT NULL,finished REAL,stage TEXT NOT NULL,session_id TEXT,
            tool_seen INTEGER NOT NULL DEFAULT 0,prompt_chars INTEGER NOT NULL DEFAULT 0,usage_json TEXT);
CREATE TABLE IF NOT EXISTS progress(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,at REAL NOT NULL,kind TEXT NOT NULL,label TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS thread_routes(conversation TEXT PRIMARY KEY,thread_ts TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS job_leases(job_id INTEGER PRIMARY KEY,owner TEXT NOT NULL,expires_at REAL NOT NULL,notes TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS topic_models(conversation TEXT PRIMARY KEY,model TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS execution_steps(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,run_id INTEGER NOT NULL,
            provider_id TEXT NOT NULL,tool TEXT NOT NULL,operation TEXT NOT NULL,status TEXT NOT NULL,exit_code INTEGER,
            may_mutate INTEGER NOT NULL DEFAULT 1,first_seen REAL NOT NULL,updated REAL NOT NULL,verified_at REAL,verified_note TEXT,
            UNIQUE(run_id,provider_id));
CREATE TABLE IF NOT EXISTS job_reviews(job_id INTEGER PRIMARY KEY,mode TEXT NOT NULL DEFAULT 'resume',
            notes TEXT NOT NULL DEFAULT '',reviewed_at REAL,version INTEGER NOT NULL DEFAULT 0,last_error TEXT,
            context_access TEXT,context_checked_at REAL,result TEXT,tool_permission_confirmed INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS review_audit(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,at REAL NOT NULL,
            action TEXT NOT NULL,notes TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS filtered_cleanup(job_id INTEGER PRIMARY KEY,done INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS shared_handoffs(
      conversation TEXT PRIMARY KEY,revision INTEGER NOT NULL DEFAULT 1,job_id INTEGER NOT NULL,
      writer_motor TEXT NOT NULL,updated REAL NOT NULL,state_json TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS execution_payloads(run_id INTEGER NOT NULL,provider_id TEXT NOT NULL,job_id INTEGER NOT NULL,
            input_text TEXT,output_text TEXT,cwd TEXT,kind TEXT,redacted INTEGER NOT NULL DEFAULT 0,
            input_truncated INTEGER NOT NULL DEFAULT 0,output_truncated INTEGER NOT NULL DEFAULT 0,
            note TEXT NOT NULL DEFAULT '',updated REAL NOT NULL,PRIMARY KEY(run_id,provider_id));
CREATE INDEX IF NOT EXISTS execution_payloads_job ON execution_payloads(job_id);
CREATE TABLE IF NOT EXISTS live_turns(job_id INTEGER PRIMARY KEY,run_id INTEGER NOT NULL,motor TEXT NOT NULL,
        started REAL NOT NULL,active INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS steering_messages(id TEXT PRIMARY KEY,job_id INTEGER NOT NULL,
        source_job_id INTEGER NOT NULL UNIQUE,kind TEXT NOT NULL,model TEXT,state TEXT NOT NULL,
        created REAL NOT NULL,updated REAL NOT NULL);
CREATE INDEX IF NOT EXISTS steering_pending ON steering_messages(job_id,state,created);
CREATE TABLE IF NOT EXISTS task_authorizations(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,proposal TEXT NOT NULL,scope TEXT NOT NULL,status TEXT NOT NULL,created REAL NOT NULL,expires_at REAL NOT NULL,actor TEXT NOT NULL,source TEXT NOT NULL,decided_at REAL,consumed_run_id INTEGER,provider_run_id INTEGER,provider_method TEXT,decision_event TEXT UNIQUE);
CREATE TABLE IF NOT EXISTS authorization_versions(job_id INTEGER PRIMARY KEY,version INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS authorization_events(event_key TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS authorization_audit(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,authorization_id INTEGER NOT NULL,at REAL NOT NULL,action TEXT NOT NULL,actor TEXT NOT NULL,source TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS review_guard(job_id INTEGER PRIMARY KEY,generation INTEGER NOT NULL DEFAULT 0,cause TEXT,armed_cause TEXT,repeat_blocked INTEGER NOT NULL DEFAULT 0,last_run INTEGER,evidence TEXT);
CREATE TABLE IF NOT EXISTS history_acceptance(job_id INTEGER PRIMARY KEY,accepted_at REAL NOT NULL);
CREATE TABLE IF NOT EXISTS review_guard_audit(id INTEGER PRIMARY KEY,job_id INTEGER,generation INTEGER,action TEXT,at REAL,evidence TEXT);
CREATE TABLE IF NOT EXISTS review_notifications(
      key TEXT PRIMARY KEY,job_id INTEGER NOT NULL,reason TEXT NOT NULL,message TEXT NOT NULL,
      events TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending',message_ts TEXT,
      not_before REAL NOT NULL DEFAULT 0,reactions_done INTEGER NOT NULL DEFAULT 0,created REAL NOT NULL);
CREATE TABLE IF NOT EXISTS review_outcomes(job_id INTEGER PRIMARY KEY,outcome TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS panel_audit(id INTEGER PRIMARY KEY,at REAL NOT NULL,action TEXT NOT NULL,before_value INTEGER,after_value INTEGER);
CREATE TABLE IF NOT EXISTS outgoing_messages(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,run_id INTEGER NOT NULL,request TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending',result TEXT,created REAL NOT NULL,updated REAL NOT NULL);
CREATE INDEX IF NOT EXISTS outgoing_run ON outgoing_messages(run_id,status);
CREATE TABLE IF NOT EXISTS job_files(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,path TEXT NOT NULL,name TEXT NOT NULL,size INTEGER NOT NULL,digest TEXT NOT NULL,status TEXT NOT NULL DEFAULT 'pending',not_before REAL NOT NULL DEFAULT 0,error TEXT,file_id TEXT,updated REAL NOT NULL,UNIQUE(job_id,name,digest));
CREATE TABLE IF NOT EXISTS access_grants(user TEXT NOT NULL,capability TEXT NOT NULL,expires_at REAL NOT NULL DEFAULT 0,created REAL NOT NULL,PRIMARY KEY(user,capability));
CREATE TABLE IF NOT EXISTS access_audit(id INTEGER PRIMARY KEY,at REAL NOT NULL,action TEXT NOT NULL,user TEXT NOT NULL,capability TEXT NOT NULL,expires_at REAL NOT NULL DEFAULT 0,source TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS gate_decisions(id INTEGER PRIMARY KEY,job_id INTEGER NOT NULL,run_id INTEGER NOT NULL,at REAL NOT NULL,verdict TEXT NOT NULL,detail TEXT NOT NULL DEFAULT '',ms INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS engine_models(motor TEXT PRIMARY KEY,models TEXT NOT NULL,updated REAL NOT NULL);
CREATE TABLE IF NOT EXISTS conversation_grants(conversation TEXT PRIMARY KEY,created REAL NOT NULL,until REAL NOT NULL);
CREATE TABLE IF NOT EXISTS parallel_jobs(job_id INTEGER PRIMARY KEY,state TEXT NOT NULL,created REAL NOT NULL,updated REAL NOT NULL);
CREATE TABLE IF NOT EXISTS engine_topic_models(conversation TEXT NOT NULL,motor TEXT NOT NULL,model TEXT NOT NULL,PRIMARY KEY(conversation,motor));

CREATE TABLE IF NOT EXISTS claude_windows(
 name TEXT PRIMARY KEY, used REAL NOT NULL, reset INTEGER NOT NULL, sampled INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS agent_notes(
 kind TEXT NOT NULL,name TEXT NOT NULL,body TEXT NOT NULL,source INTEGER NOT NULL,
 PRIMARY KEY(kind,name));
CREATE TABLE IF NOT EXISTS agent_feedback(job INTEGER PRIMARY KEY,rating TEXT NOT NULL,stamp REAL NOT NULL);
CREATE TABLE IF NOT EXISTS agent_actions(stamp TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS agent_stops(run INTEGER PRIMARY KEY,requested REAL NOT NULL);
CREATE TABLE IF NOT EXISTS agent_watches(
 job INTEGER PRIMARY KEY, url TEXT NOT NULL, thread TEXT NOT NULL,
 next REAL NOT NULL, expires REAL NOT NULL, state TEXT NOT NULL DEFAULT '', revision INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS reminders(
 id INTEGER PRIMARY KEY, job_id INTEGER NOT NULL, event TEXT NOT NULL, motor TEXT NOT NULL, note TEXT NOT NULL,
 due REAL NOT NULL, status TEXT NOT NULL DEFAULT 'pending', created REAL NOT NULL);
CREATE INDEX IF NOT EXISTS reminders_due ON reminders(status,due);
CREATE TABLE IF NOT EXISTS agent_project_history(
 job INTEGER PRIMARY KEY, project TEXT NOT NULL, origin INTEGER NOT NULL, facts TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS agent_project_by_origin ON agent_project_history(project,origin,job);
CREATE TABLE IF NOT EXISTS agent_thread_watch(
 job INTEGER PRIMARY KEY, channel TEXT NOT NULL, root TEXT NOT NULL, destination TEXT NOT NULL,
 seen TEXT NOT NULL, due REAL NOT NULL, expires REAL NOT NULL, revision INTEGER NOT NULL DEFAULT 0);
