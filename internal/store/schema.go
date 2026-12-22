package store

// migrations are applied in order, once each. Adding a migration is the only
// supported way to change the schema.
var migrations = []string{
	`CREATE TABLE runs (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		workflow      TEXT      NOT NULL,
		workflow_hash TEXT      NOT NULL,
		state         TEXT      NOT NULL,
		trigger       TEXT      NOT NULL DEFAULT 'manual',
		run_dir       TEXT      NOT NULL,
		resumed_from  INTEGER,
		started_at    TIMESTAMP NOT NULL,
		ended_at      TIMESTAMP,
		error         TEXT      NOT NULL DEFAULT ''
	);
	CREATE INDEX idx_runs_workflow ON runs(workflow, id DESC);

	CREATE TABLE step_runs (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		run_id     INTEGER   NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
		step_id    TEXT      NOT NULL,
		state      TEXT      NOT NULL,
		started_at TIMESTAMP,
		ended_at   TIMESTAMP,
		error      TEXT      NOT NULL DEFAULT '',
		note       TEXT      NOT NULL DEFAULT '',
		UNIQUE(run_id, step_id)
	);

	CREATE TABLE step_items (
		id            INTEGER PRIMARY KEY AUTOINCREMENT,
		step_run_id   INTEGER   NOT NULL REFERENCES step_runs(id) ON DELETE CASCADE,
		idx           INTEGER   NOT NULL,
		state         TEXT      NOT NULL,
		attempt       INTEGER   NOT NULL DEFAULT 0,
		exit_code     INTEGER   NOT NULL DEFAULT 0,
		jail_dir      TEXT      NOT NULL DEFAULT '',
		cache_key     TEXT      NOT NULL DEFAULT '',
		result        TEXT      NOT NULL DEFAULT '',
		excerpt       TEXT      NOT NULL DEFAULT '',
		outputs       TEXT      NOT NULL DEFAULT '{}',
		input_tokens  INTEGER   NOT NULL DEFAULT 0,
		output_tokens INTEGER   NOT NULL DEFAULT 0,
		cost_usd      REAL      NOT NULL DEFAULT 0,
		started_at    TIMESTAMP,
		ended_at      TIMESTAMP,
		error         TEXT      NOT NULL DEFAULT '',
		UNIQUE(step_run_id, idx)
	);

	CREATE TABLE workflow_locks (
		workflow    TEXT      PRIMARY KEY,
		run_id      INTEGER   NOT NULL,
		acquired_at TIMESTAMP NOT NULL
	);

	CREATE TABLE cache_entries (
		key          TEXT      PRIMARY KEY,
		step_id      TEXT      NOT NULL,
		result       TEXT      NOT NULL DEFAULT '',
		outputs      TEXT      NOT NULL DEFAULT '{}',
		artifact_dir TEXT      NOT NULL DEFAULT '',
		created_at   TIMESTAMP NOT NULL
	);`,

	// The lock records who holds it, so a lock left behind by a process that
	// was killed or lost to a reboot can be told apart from a live one.
	`ALTER TABLE workflow_locks ADD COLUMN pid INTEGER NOT NULL DEFAULT 0;`,

	// What ran an item and what it used, so runs can be grouped by harness
	// and their real token use read without opening each log.
	`ALTER TABLE step_items ADD COLUMN harness TEXT NOT NULL DEFAULT '';
	 ALTER TABLE step_items ADD COLUMN model TEXT NOT NULL DEFAULT '';
	 ALTER TABLE step_items ADD COLUMN cache_read_tokens INTEGER NOT NULL DEFAULT 0;
	 ALTER TABLE step_items ADD COLUMN cache_write_tokens INTEGER NOT NULL DEFAULT 0;
	 ALTER TABLE step_items ADD COLUMN turns INTEGER NOT NULL DEFAULT 0;`,

	// Where a run was started from and by which process, and which
	// schedulers are up, so a reader can tell a run in a terminal from one
	// in the background, and a schedule nobody is serving from a quiet one.
	`ALTER TABLE runs ADD COLUMN origin TEXT NOT NULL DEFAULT '';
	 ALTER TABLE runs ADD COLUMN pid INTEGER NOT NULL DEFAULT 0;
	 CREATE TABLE daemons (
		pid        INTEGER   PRIMARY KEY,
		origin     TEXT      NOT NULL,
		dir        TEXT      NOT NULL DEFAULT '',
		started_at TIMESTAMP NOT NULL
	 );`,

	// The file a run's workflow came from, so a run stopped for approval can
	// be continued without being told again; the approvals themselves; and
	// the named resources only one step at a time may hold.
	`ALTER TABLE runs ADD COLUMN workflow_path TEXT NOT NULL DEFAULT '';
	 CREATE TABLE approvals (
		run_id     INTEGER   NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
		step_id    TEXT      NOT NULL,
		decided_at TIMESTAMP NOT NULL,
		PRIMARY KEY (run_id, step_id)
	 );
	 CREATE TABLE resource_locks (
		name        TEXT      PRIMARY KEY,
		run_id      INTEGER   NOT NULL,
		step_id     TEXT      NOT NULL,
		pid         INTEGER   NOT NULL,
		acquired_at TIMESTAMP NOT NULL
	 );`,

	// When a run that waits for approval stops waiting.
	`ALTER TABLE runs ADD COLUMN approval_deadline TIMESTAMP;`,

	// An item waiting for a usage limit: the agent session to continue and
	// when the limit resets, so the wait survives the process that began it.
	`ALTER TABLE step_items ADD COLUMN session_id TEXT NOT NULL DEFAULT '';
	 ALTER TABLE step_items ADD COLUMN parked_until TIMESTAMP;`,

	// When a scheduler last set out to continue this run, so that two
	// schedulers do not both do it.
	`ALTER TABLE runs ADD COLUMN resume_claimed_at TIMESTAMP;`,
}

func migrationCount() int { return len(migrations) }
