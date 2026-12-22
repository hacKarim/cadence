// Package store persists runs, steps, items and the step cache in SQLite. It
// is the single source of truth: the engine, the CLI and the TUI all read it
// directly rather than talking to each other.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

// Store is an open cadence database.
type Store struct {
	db        *sql.DB
	cacheRoot string
	// HolderGone overrides how a lock holder is judged to have exited. Tests
	// set it; production leaves it nil and asks the operating system.
	HolderGone func(pid int, acquired time.Time) bool
}

// Run is one execution of a workflow.
type Run struct {
	ID           int64
	Workflow     string
	WorkflowHash string
	State        State
	Trigger      string
	// Origin is where the run was started from: one of the Origin constants,
	// or empty for a run recorded before origins were. PID is the process
	// that ran it.
	Origin string
	PID    int
	// WorkflowPath is the file the workflow was read from, or empty.
	WorkflowPath string
	RunDir       string
	ResumedFrom  *int64
	StartedAt    time.Time
	EndedAt      *time.Time
	Error        string
}

// StepRun is one step within a run.
type StepRun struct {
	ID        int64
	RunID     int64
	StepID    string
	State     State
	StartedAt *time.Time
	EndedAt   *time.Time
	// Error explains a failure. Note explains a non-failure, such as a step
	// that was skipped or inherited, so the two are never confused in output.
	Error string
	Note  string
	Items []StepItem
}

// StepItem is one fan-out item of a step. A step without for_each has exactly
// one item at index 0, so the engine has a single code path.
type StepItem struct {
	ID           int64
	StepRunID    int64
	Index        int
	State        State
	Attempt      int
	ExitCode     int
	JailDir      string
	CacheKey     string
	Result       string
	Excerpt      string
	Outputs      map[string]any
	InputTokens  int
	OutputTokens int
	CostUSD      float64
	StartedAt    *time.Time
	EndedAt      *time.Time
	Error        string
	// Harness is what executed the item: "shell" for a command, or the agent
	// backend's name. Empty on items recorded before it was tracked.
	Harness string
	// Model is the model the agent reported using.
	Model string
	// CacheReadTokens and CacheWriteTokens are the prompt-cache share of the
	// input, which InputTokens does not include and which is usually most of it.
	CacheReadTokens  int
	CacheWriteTokens int
	// Turns is how many agent turns the item took.
	Turns int
}

// RunTree is a run with its steps and their items, for display.
type RunTree struct {
	Run   Run
	Steps []StepRun
}

// Open opens or creates the database and applies any pending migrations.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite3", path+"?_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=on")
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, cacheRoot: filepath.Join(filepath.Dir(path), "cache")}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY, applied_at TIMESTAMP NOT NULL)`); err != nil {
		return err
	}
	var applied int
	if err := s.db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&applied); err != nil {
		return err
	}
	for i := applied; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, i+1, time.Now()); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// CreateRun inserts a run and fills in its id.
func (s *Store) CreateRun(r *Run) error {
	res, err := s.db.Exec(
		`INSERT INTO runs (workflow, workflow_hash, state, trigger, run_dir, resumed_from, started_at, ended_at, error, origin, pid, workflow_path)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		r.Workflow, r.WorkflowHash, string(r.State), r.Trigger, r.RunDir, r.ResumedFrom, r.StartedAt, r.EndedAt, r.Error, r.Origin, r.PID, r.WorkflowPath)
	if err != nil {
		return err
	}
	r.ID, err = res.LastInsertId()
	return err
}

// UpdateRun writes back a run's mutable fields.
func (s *Store) UpdateRun(r *Run) error {
	_, err := s.db.Exec(`UPDATE runs SET state=?, ended_at=?, error=? WHERE id=?`,
		string(r.State), r.EndedAt, r.Error, r.ID)
	return err
}

const runCols = `id, workflow, workflow_hash, state, trigger, run_dir, resumed_from, started_at, ended_at, error, origin, pid, workflow_path`

func scanRun(sc interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var state string
	err := sc.Scan(&r.ID, &r.Workflow, &r.WorkflowHash, &state, &r.Trigger, &r.RunDir, &r.ResumedFrom, &r.StartedAt, &r.EndedAt, &r.Error, &r.Origin, &r.PID, &r.WorkflowPath)
	r.State = State(state)
	return r, err
}

// GetRun returns one run by id.
func (s *Store) GetRun(id int64) (*Run, error) {
	r, err := scanRun(s.db.QueryRow(`SELECT `+runCols+` FROM runs WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// ListRuns returns the most recent runs, optionally filtered by workflow.
func (s *Store) ListRuns(workflow string, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT ` + runCols + ` FROM runs`
	args := []any{}
	if workflow != "" {
		q += ` WHERE workflow=?`
		args = append(args, workflow)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CreateStepRun inserts a step row and fills in its id.
func (s *Store) CreateStepRun(sr *StepRun) error {
	res, err := s.db.Exec(
		`INSERT INTO step_runs (run_id, step_id, state, started_at, ended_at, error, note) VALUES (?,?,?,?,?,?,?)`,
		sr.RunID, sr.StepID, string(sr.State), sr.StartedAt, sr.EndedAt, sr.Error, sr.Note)
	if err != nil {
		return err
	}
	sr.ID, err = res.LastInsertId()
	return err
}

// UpdateStepRun writes back a step's mutable fields.
func (s *Store) UpdateStepRun(sr *StepRun) error {
	_, err := s.db.Exec(`UPDATE step_runs SET state=?, started_at=?, ended_at=?, error=?, note=? WHERE id=?`,
		string(sr.State), sr.StartedAt, sr.EndedAt, sr.Error, sr.Note, sr.ID)
	return err
}

// CreateItem inserts a step item and fills in its id.
func (s *Store) CreateItem(it *StepItem) error {
	outs, err := json.Marshal(orEmptyMap(it.Outputs))
	if err != nil {
		return err
	}
	res, err := s.db.Exec(
		`INSERT INTO step_items (step_run_id, idx, state, attempt, exit_code, jail_dir, cache_key,
		  result, excerpt, outputs, input_tokens, output_tokens, cost_usd, started_at, ended_at, error,
		  harness, model, cache_read_tokens, cache_write_tokens, turns)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		it.StepRunID, it.Index, string(it.State), it.Attempt, it.ExitCode, it.JailDir, it.CacheKey,
		it.Result, it.Excerpt, string(outs), it.InputTokens, it.OutputTokens, it.CostUSD,
		it.StartedAt, it.EndedAt, it.Error,
		it.Harness, it.Model, it.CacheReadTokens, it.CacheWriteTokens, it.Turns)
	if err != nil {
		return err
	}
	it.ID, err = res.LastInsertId()
	return err
}

// UpdateItem writes back an item's mutable fields.
func (s *Store) UpdateItem(it *StepItem) error {
	outs, err := json.Marshal(orEmptyMap(it.Outputs))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`UPDATE step_items SET state=?, attempt=?, exit_code=?, jail_dir=?, cache_key=?, result=?,
		   excerpt=?, outputs=?, input_tokens=?, output_tokens=?, cost_usd=?, started_at=?, ended_at=?, error=?,
		   harness=?, model=?, cache_read_tokens=?, cache_write_tokens=?, turns=?
		 WHERE id=?`,
		string(it.State), it.Attempt, it.ExitCode, it.JailDir, it.CacheKey, it.Result,
		it.Excerpt, string(outs), it.InputTokens, it.OutputTokens, it.CostUSD,
		it.StartedAt, it.EndedAt, it.Error,
		it.Harness, it.Model, it.CacheReadTokens, it.CacheWriteTokens, it.Turns, it.ID)
	return err
}

func orEmptyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// RunTree returns a run with its steps and items, ordered for display.
func (s *Store) RunTree(id int64) (*RunTree, error) {
	run, err := s.GetRun(id)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(
		`SELECT id, run_id, step_id, state, started_at, ended_at, error, note FROM step_runs WHERE run_id=? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tree := &RunTree{Run: *run}
	for rows.Next() {
		var sr StepRun
		var state string
		if err := rows.Scan(&sr.ID, &sr.RunID, &sr.StepID, &state, &sr.StartedAt, &sr.EndedAt, &sr.Error, &sr.Note); err != nil {
			return nil, err
		}
		sr.State = State(state)
		tree.Steps = append(tree.Steps, sr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range tree.Steps {
		items, err := s.itemsFor(tree.Steps[i].ID)
		if err != nil {
			return nil, err
		}
		tree.Steps[i].Items = items
	}
	return tree, nil
}

func (s *Store) itemsFor(stepRunID int64) ([]StepItem, error) {
	rows, err := s.db.Query(
		`SELECT id, step_run_id, idx, state, attempt, exit_code, jail_dir, cache_key, result, excerpt,
		   outputs, input_tokens, output_tokens, cost_usd, started_at, ended_at, error,
		   harness, model, cache_read_tokens, cache_write_tokens, turns
		 FROM step_items WHERE step_run_id=? ORDER BY idx`, stepRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StepItem
	for rows.Next() {
		var it StepItem
		var state, outs string
		if err := rows.Scan(&it.ID, &it.StepRunID, &it.Index, &state, &it.Attempt, &it.ExitCode,
			&it.JailDir, &it.CacheKey, &it.Result, &it.Excerpt, &outs,
			&it.InputTokens, &it.OutputTokens, &it.CostUSD, &it.StartedAt, &it.EndedAt, &it.Error,
			&it.Harness, &it.Model, &it.CacheReadTokens, &it.CacheWriteTokens, &it.Turns); err != nil {
			return nil, err
		}
		it.State = State(state)
		if err := json.Unmarshal([]byte(outs), &it.Outputs); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// RunSummary is what a run used and how its items ended, added up across
// every step. It lets a list of runs show cost and outcome without loading
// each run's steps.
type RunSummary struct {
	RunID            int64
	Items            int
	Failed           int
	Waiting          int
	InputTokens      int
	OutputTokens     int
	CacheReadTokens  int
	CacheWriteTokens int
	CostUSD          float64
	// Harnesses lists the distinct harnesses that ran the run's items.
	Harnesses []string
	// Models lists the distinct models its agent items reported.
	Models []string
}

// TotalTokens is everything the run sent and received, cache included.
func (r RunSummary) TotalTokens() int {
	return r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens
}

// RunSummaries returns a summary for every run that has items, keyed by run.
func (s *Store) RunSummaries() (map[int64]RunSummary, error) {
	rows, err := s.db.Query(`
		SELECT sr.run_id, count(*),
		       sum(si.state = 'failed'), sum(si.state = 'waiting'),
		       sum(si.input_tokens), sum(si.output_tokens),
		       sum(si.cache_read_tokens), sum(si.cache_write_tokens), sum(si.cost_usd),
		       coalesce(group_concat(DISTINCT CASE
		           WHEN si.harness != '' THEN si.harness
		           WHEN si.input_tokens + si.output_tokens > 0 OR si.cost_usd > 0 THEN 'claude'
		           ELSE 'shell' END), ''),
		       coalesce(group_concat(DISTINCT nullif(si.model, '')), '')
		FROM step_items si JOIN step_runs sr ON sr.id = si.step_run_id
		GROUP BY sr.run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]RunSummary{}
	for rows.Next() {
		var r RunSummary
		var harnesses, models string
		if err := rows.Scan(&r.RunID, &r.Items, &r.Failed, &r.Waiting, &r.InputTokens, &r.OutputTokens,
			&r.CacheReadTokens, &r.CacheWriteTokens, &r.CostUSD, &harnesses, &models); err != nil {
			return nil, err
		}
		r.Harnesses, r.Models = splitList(harnesses), splitList(models)
		out[r.RunID] = r
	}
	return out, rows.Err()
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	sort.Strings(parts)
	return parts
}

// AcquireWorkflowLock takes the exclusive run lock for a workflow. It returns
// false when another run already holds it, which is how the concurrency
// policy is enforced across processes.
//
// A lock whose holder no longer exists is taken over. Without that, a daemon
// killed mid-run, or a machine rebooted under it, would leave the workflow
// locked for good and every later schedule would be skipped.
func (s *Store) AcquireWorkflowLock(workflow string, runID int64) (bool, error) {
	for try := 0; try < 2; try++ {
		res, err := s.db.Exec(
			`INSERT OR IGNORE INTO workflow_locks (workflow, run_id, acquired_at, pid) VALUES (?,?,?,?)`,
			workflow, runID, time.Now(), os.Getpid())
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 1 {
			return n == 1, err
		}

		var pid int
		var acquired time.Time
		err = s.db.QueryRow(`SELECT pid, acquired_at FROM workflow_locks WHERE workflow=?`, workflow).Scan(&pid, &acquired)
		if err == sql.ErrNoRows {
			continue // released between the two statements
		}
		if err != nil {
			return false, err
		}
		if !s.holderGone(pid, acquired) {
			return false, nil
		}
		// Only the exact lock that was examined is removed, so two processes
		// that both find it stale cannot both take it.
		if _, err := s.db.Exec(`DELETE FROM workflow_locks WHERE workflow=? AND pid=? AND acquired_at=?`,
			workflow, pid, acquired); err != nil {
			return false, err
		}
		if err := s.markInterrupted(workflow); err != nil {
			return false, err
		}
	}
	return false, nil
}

// InterruptedNote is the error recorded on a run whose process disappeared.
const InterruptedNote = "interrupted: the process running it exited before the run finished"

// markInterrupted closes the runs a vanished process left open, so they stop
// reading as still in progress and can be resumed.
func (s *Store) markInterrupted(workflow string) error {
	return s.closeRuns(`workflow=?2`, workflow)
}

// closeRuns marks the running runs matching a condition, and everything
// still open inside them, as ended by their process disappearing. The
// condition is written against the runs table with ?2 as its argument.
func (s *Store) closeRuns(where string, arg any) error {
	now := time.Now()
	open := `state IN ('running','waiting','pending','ready')`
	runs := `SELECT id FROM runs WHERE state='running' AND ` + where
	stmts := []string{
		`UPDATE step_items SET state='cancelled', ended_at=?1 WHERE ` + open + ` AND step_run_id IN (
			SELECT id FROM step_runs WHERE run_id IN (` + runs + `))`,
		`UPDATE step_runs SET state='cancelled', ended_at=?1 WHERE ` + open + ` AND run_id IN (` + runs + `)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q, now, arg); err != nil {
			return err
		}
	}
	_, err := s.db.Exec(`UPDATE runs SET state='failed', ended_at=?1, error=?3 WHERE state='running' AND `+where,
		now, arg, InterruptedNote)
	return err
}

// SweepInterrupted finds the runs still recorded as running whose process is
// gone, closes them, and frees the locks that process held. It returns the
// runs it closed. Without it such a run reads as in progress for ever, and
// under concurrency: skip it silently blocks every later schedule.
//
// A run with no recorded process predates the record and is left alone.
func (s *Store) SweepInterrupted() ([]Run, error) {
	rows, err := s.db.Query(`SELECT ` + runCols + ` FROM runs WHERE state='running' AND pid != 0`)
	if err != nil {
		return nil, err
	}
	var open []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		open = append(open, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var swept []Run
	for _, r := range open {
		if !s.holderGone(r.PID, r.StartedAt) {
			continue
		}
		if err := s.closeRuns(`id=?2`, r.ID); err != nil {
			return swept, err
		}
		if _, err := s.db.Exec(`DELETE FROM workflow_locks WHERE pid=? AND workflow=?`, r.PID, r.Workflow); err != nil {
			return swept, err
		}
		if _, err := s.db.Exec(`DELETE FROM resource_locks WHERE run_id=?`, r.ID); err != nil {
			return swept, err
		}
		r.State, r.Error = StateFailed, InterruptedNote
		// A run that was only waiting for a usage limit lost nothing: say
		// that it will be continued, and from when.
		var until time.Time
		if err := s.db.QueryRow(`SELECT i.parked_until FROM step_items i JOIN step_runs sr ON sr.id=i.step_run_id
			WHERE sr.run_id=? AND i.parked_until IS NOT NULL ORDER BY i.parked_until DESC LIMIT 1`, r.ID).Scan(&until); err == nil {
			r.Error = InterruptedNote + "; it was waiting for a usage limit, and the scheduler continues it after " + until.Local().Format("Mon 15:04")
			_, _ = s.db.Exec(`UPDATE runs SET error=? WHERE id=?`, r.Error, r.ID)
		}
		swept = append(swept, r)
	}
	return swept, nil
}

func (s *Store) holderGone(pid int, acquired time.Time) bool {
	if s.HolderGone != nil {
		return s.HolderGone(pid, acquired)
	}
	return processGone(pid, acquired)
}

// ReleaseWorkflowLock frees a workflow's run lock.
func (s *Store) ReleaseWorkflowLock(workflow string) error {
	_, err := s.db.Exec(`DELETE FROM workflow_locks WHERE workflow=?`, workflow)
	return err
}

// Where a run can be started from.
const (
	OriginTerminal       = "terminal"        // cadence run, typed into a terminal
	OriginBackground     = "background"      // cadence run with no terminal: a script, cron, another program
	OriginDaemonTerminal = "daemon-terminal" // the scheduler, running in a terminal window
	OriginDaemonService  = "daemon-service"  // the scheduler, running as a launchd or systemd service
	// OriginDaemonBackground is the scheduler started detached, with no
	// terminal and no service manager: whoever started it can stop it.
	OriginDaemonBackground = "daemon-background"
	// OriginDaemonResume is a run the scheduler started to continue one that
	// stopped while waiting for a usage limit.
	OriginDaemonResume = "daemon-resume"
)

// Daemon is a scheduler process that announced itself.
type Daemon struct {
	PID       int
	Origin    string
	Dir       string
	StartedAt time.Time
}

// RegisterDaemon records that a scheduler is up. Rows left by schedulers
// that were killed are dropped here, so the table does not grow.
func (s *Store) RegisterDaemon(d Daemon) error {
	if _, err := s.Daemons(); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT OR REPLACE INTO daemons (pid, origin, dir, started_at) VALUES (?,?,?,?)`,
		d.PID, d.Origin, d.Dir, d.StartedAt)
	return err
}

// UnregisterDaemon removes a scheduler that is shutting down.
func (s *Store) UnregisterDaemon(pid int) error {
	_, err := s.db.Exec(`DELETE FROM daemons WHERE pid=?`, pid)
	return err
}

// Daemons lists the schedulers that are still running. One that died without
// saying so is removed rather than reported.
func (s *Store) Daemons() ([]Daemon, error) {
	rows, err := s.db.Query(`SELECT pid, origin, dir, started_at FROM daemons ORDER BY started_at`)
	if err != nil {
		return nil, err
	}
	var all []Daemon
	for rows.Next() {
		var d Daemon
		if err := rows.Scan(&d.PID, &d.Origin, &d.Dir, &d.StartedAt); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var live []Daemon
	for _, d := range all {
		if s.holderGone(d.PID, d.StartedAt) {
			if err := s.UnregisterDaemon(d.PID); err != nil {
				return nil, err
			}
			continue
		}
		live = append(live, d)
	}
	return live, nil
}

// RunAlive reports whether the process that started a run is still there.
// A run with no recorded process is taken to be alive: there is nothing to
// say otherwise.
func (s *Store) RunAlive(r Run) bool {
	return r.PID == 0 || !s.holderGone(r.PID, r.StartedAt)
}

// ---- approvals ---------------------------------------------------------

// Approve records a person's yes for the steps a blocked run stopped at, and
// marks the run and those steps approved. It returns the steps it approved.
// The run that continues the work checks Approved before each gated step.
func (s *Store) Approve(runID int64) ([]string, error) {
	tree, err := s.RunTree(runID)
	if err != nil {
		return nil, err
	}
	if tree.Run.State != StateBlocked {
		return nil, fmt.Errorf("run %d is %s, not waiting for approval", runID, tree.Run.State)
	}
	now := time.Now()
	var steps []string
	for _, st := range tree.Steps {
		if st.State == StateBlocked {
			steps = append(steps, st.StepID)
		}
	}
	// The run is claimed first and only if it still waits, so two answers
	// given at once (two approvals, or an approval and a rejection or the
	// expiry) cannot both take effect.
	res, err := s.db.Exec(`UPDATE runs SET state=?, error=? WHERE id=? AND state='blocked'`, string(StateApproved),
		"approved "+now.Local().Format("Mon Jan 2 15:04")+": "+strings.Join(steps, ", "), runID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, fmt.Errorf("run %d is no longer waiting for approval", runID)
	}
	steps = nil
	for _, st := range tree.Steps {
		if st.State != StateBlocked {
			continue
		}
		if _, err := s.db.Exec(`INSERT OR REPLACE INTO approvals (run_id, step_id, decided_at) VALUES (?,?,?)`, runID, st.StepID, now); err != nil {
			return nil, err
		}
		if _, err := s.db.Exec(`UPDATE step_runs SET state=?, ended_at=? WHERE id=?`, string(StateApproved), now, st.ID); err != nil {
			return nil, err
		}
		steps = append(steps, st.StepID)
	}
	return steps, nil
}

// Approved reports whether a step of a run was approved.
func (s *Store) Approved(runID int64, stepID string) (bool, error) {
	// The yes was given to the run that stopped at the gate. A run that
	// continues it, and any run that continues that one, inherits it.
	for hops := 0; hops < 100; hops++ {
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM approvals WHERE run_id=? AND step_id=?`, runID, stepID).Scan(&n); err != nil {
			return false, err
		}
		if n > 0 {
			return true, nil
		}
		var from *int64
		if err := s.db.QueryRow(`SELECT resumed_from FROM runs WHERE id=?`, runID).Scan(&from); err != nil || from == nil {
			return false, nil
		}
		runID = *from
	}
	return false, nil
}

// Reject ends a blocked run with a person's no. Nothing continues from it.
func (s *Store) Reject(runID int64) error {
	r, err := s.GetRun(runID)
	if err != nil {
		return err
	}
	if r.State != StateBlocked {
		return fmt.Errorf("run %d is %s, not waiting for approval", runID, r.State)
	}
	now := time.Now()
	res, err := s.db.Exec(`UPDATE runs SET state='cancelled', ended_at=?, error=? WHERE id=? AND state='blocked'`, now,
		"rejected "+now.Local().Format("Mon Jan 2 15:04"), runID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("run %d is no longer waiting for approval", runID)
	}
	_, err = s.db.Exec(`UPDATE step_runs SET state='cancelled', ended_at=? WHERE run_id=? AND state IN ('blocked','pending')`, now, runID)
	return err
}

// MarkParked records that an item waits for a usage limit until the given
// instant, and the agent session it should continue afterwards. The record
// outlives the process, so a run cut short while it waited can be picked up
// where it stopped.
func (s *Store) MarkParked(itemID int64, session string, until time.Time) error {
	_, err := s.db.Exec(`UPDATE step_items SET session_id=?, parked_until=? WHERE id=?`, session, until, itemID)
	return err
}

// ClaimResume takes the right to continue a run, and reports whether it was
// taken. A claim older than stale is one whose continuation never appeared,
// and may be taken again.
func (s *Store) ClaimResume(runID int64, now time.Time, stale time.Duration) (bool, error) {
	res, err := s.db.Exec(`UPDATE runs SET resume_claimed_at=? WHERE id=? AND (resume_claimed_at IS NULL OR resume_claimed_at < ?)`,
		now.UTC(), runID, now.Add(-stale).UTC())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// TouchResumeClaim keeps a claim fresh while its continuation is still at
// work, so nobody else takes it for abandoned.
func (s *Store) TouchResumeClaim(runID int64, now time.Time) error {
	_, err := s.db.Exec(`UPDATE runs SET resume_claimed_at=? WHERE id=?`, now.UTC(), runID)
	return err
}

// Continued reports whether another run has carried this one on.
func (s *Store) Continued(runID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM runs WHERE resumed_from=?`, runID).Scan(&n)
	return n > 0, err
}

// ClearParked records that an item's wait is over.
func (s *Store) ClearParked(itemID int64) error {
	_, err := s.db.Exec(`UPDATE step_items SET parked_until=NULL WHERE id=?`, itemID)
	return err
}

// ParkedItem is what a run left behind for an item that was waiting for a
// usage limit when the run stopped.
type ParkedItem struct {
	Session string
	JailDir string
	Until   time.Time
}

// ParkedItem returns the waiting item a run left for a step and index, or nil.
func (s *Store) ParkedItem(runID int64, stepID string, index int) (*ParkedItem, error) {
	var p ParkedItem
	err := s.db.QueryRow(`SELECT i.session_id, i.jail_dir, i.parked_until FROM step_items i
		JOIN step_runs sr ON sr.id = i.step_run_id
		WHERE sr.run_id=? AND sr.step_id=? AND i.idx=? AND i.parked_until IS NOT NULL
		ORDER BY i.id DESC LIMIT 1`, runID, stepID, index).Scan(&p.Session, &p.JailDir, &p.Until)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// ParkedRun is a run that stopped while it waited for a usage limit.
type ParkedRun struct {
	Run
	// Until is when the last of its waits ends.
	Until time.Time
}

// ParkedRuns lists the runs that stopped while waiting for a usage limit and
// that nothing has continued yet. A run counts when its process died, or when
// it was cancelled together with the scheduler that was running it: a run
// someone stopped by hand in a terminal is theirs to resume.
func (s *Store) ParkedRuns() ([]ParkedRun, error) {
	rows, err := s.db.Query(`SELECT r.id FROM runs r
		JOIN step_runs sr ON sr.run_id = r.id
		JOIN step_items i ON i.step_run_id = sr.id
		WHERE i.parked_until IS NOT NULL
		  AND ((r.state='failed' AND r.error LIKE ?) OR (r.state='cancelled' AND r.origin LIKE 'daemon%'))
		  AND NOT EXISTS (SELECT 1 FROM runs n WHERE n.resumed_from = r.id)
		GROUP BY r.id ORDER BY r.id`, InterruptedNote+"%")
	if err != nil {
		return nil, err
	}
	type hit struct{ id int64 }
	var hits []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.id); err != nil {
			rows.Close()
			return nil, err
		}
		hits = append(hits, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []ParkedRun
	for _, h := range hits {
		r, err := s.GetRun(h.id)
		if err != nil {
			return out, err
		}
		var until time.Time
		if err := s.db.QueryRow(`SELECT i.parked_until FROM step_items i JOIN step_runs sr ON sr.id=i.step_run_id
			WHERE sr.run_id=? AND i.parked_until IS NOT NULL ORDER BY i.parked_until DESC LIMIT 1`, h.id).Scan(&until); err != nil {
			return out, err
		}
		out = append(out, ParkedRun{Run: *r, Until: until})
	}
	return out, nil
}

// ExpiredNote starts the error of a run whose approval nobody gave in time.
const ExpiredNote = "approval expired"

// SetApprovalDeadline records when a blocked run stops waiting.
func (s *Store) SetApprovalDeadline(runID int64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE runs SET approval_deadline=? WHERE id=?`, at, runID)
	return err
}

// ApprovalDeadline returns when a blocked run stops waiting, or nil when it
// waits for ever.
func (s *Store) ApprovalDeadline(runID int64) (*time.Time, error) {
	var at *time.Time
	err := s.db.QueryRow(`SELECT approval_deadline FROM runs WHERE id=?`, runID).Scan(&at)
	return at, err
}

// ExpireBlocked ends the runs that have waited for approval past their
// deadline, and returns them. Such a run is closed as cancelled with a note
// starting with ExpiredNote: nothing continues from it, and the schedule of
// its workflow is free again.
func (s *Store) ExpireBlocked(now time.Time) ([]Run, error) {
	rows, err := s.db.Query(`SELECT id, approval_deadline FROM runs WHERE state='blocked' AND approval_deadline IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	var due []int64
	for rows.Next() {
		var id int64
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			rows.Close()
			return nil, err
		}
		if !at.After(now) {
			due = append(due, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var expired []Run
	for _, id := range due {
		if _, err := s.db.Exec(`UPDATE step_runs SET state='cancelled', ended_at=? WHERE run_id=? AND state IN ('blocked','pending')`, now, id); err != nil {
			return expired, err
		}
		res, err := s.db.Exec(`UPDATE runs SET state='cancelled', ended_at=?, error=? WHERE id=? AND state='blocked'`, now,
			ExpiredNote+" "+now.Local().Format("Mon Jan 2 15:04")+": nobody approved it in time", id)
		if err != nil {
			return expired, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // approved or rejected in the meantime
		}
		if r, err := s.GetRun(id); err == nil {
			expired = append(expired, *r)
		}
	}
	return expired, nil
}

// BlockedRun returns the newest run of a workflow that waits for approval,
// or nil when there is none.
func (s *Store) BlockedRun(workflow string) (*Run, error) {
	r, err := scanRun(s.db.QueryRow(`SELECT `+runCols+` FROM runs WHERE workflow=? AND state='blocked' ORDER BY id DESC LIMIT 1`, workflow))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// ---- resources ---------------------------------------------------------

// ResourceHolder is who holds a named resource.
type ResourceHolder struct {
	RunID  int64
	StepID string
	PID    int
	Since  time.Time
}

// AcquireResource takes a named resource for a step, or reports who holds
// it. A resource left held by a process that no longer exists is taken over.
func (s *Store) AcquireResource(name string, runID int64, stepID string) (bool, ResourceHolder, error) {
	// Each step is one statement that either takes the lock or does not, so
	// two processes asking at the same moment cannot both win, and neither
	// holds a read open while it waits to write: a transaction that reads
	// and then writes is refused outright by SQLite when another writer got
	// in between, which failed a step that should only have waited.
	res, err := s.db.Exec(`INSERT OR IGNORE INTO resource_locks (name, run_id, step_id, pid, acquired_at) VALUES (?,?,?,?,?)`,
		name, runID, stepID, os.Getpid(), time.Now())
	if err != nil {
		return false, ResourceHolder{}, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return true, ResourceHolder{}, nil
	}
	var h ResourceHolder
	err = s.db.QueryRow(`SELECT run_id, step_id, pid, acquired_at FROM resource_locks WHERE name=?`, name).
		Scan(&h.RunID, &h.StepID, &h.PID, &h.Since)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, h, nil // released a moment ago; the caller asks again
	case err != nil:
		return false, h, err
	case !s.holderGone(h.PID, h.Since):
		return false, h, nil
	}
	// The holder died. Take its lock over, unless someone else just did.
	res, err = s.db.Exec(`UPDATE resource_locks SET run_id=?, step_id=?, pid=?, acquired_at=? WHERE name=? AND run_id=? AND pid=?`,
		runID, stepID, os.Getpid(), time.Now(), name, h.RunID, h.PID)
	if err != nil {
		return false, h, err
	}
	n, _ := res.RowsAffected()
	return n == 1, h, nil
}

// ReleaseResource gives a named resource back, if this run holds it.
func (s *Store) ReleaseResource(name string, runID int64) error {
	_, err := s.db.Exec(`DELETE FROM resource_locks WHERE name=? AND run_id=?`, name, runID)
	return err
}

// RunNote is what a reader needs to know about a run beyond its state: until
// when it waits, and what continues it.
type RunNote struct {
	ApproveBy   *time.Time // a run waiting for approval is ended after this
	WaitsUntil  *time.Time // a live run is parked on a usage limit until this
	ContinuesAt *time.Time // a run that stopped while parked; the scheduler continues it after this
	ContinuedBy int64      // the latest run that continued this one, 0 for none
}

// RunNotes returns the notes of the runs that have any. A run that stopped
// while parked longer than maxAge ago is not reported as to be continued.
func (s *Store) RunNotes(now time.Time, maxAge time.Duration) (map[int64]RunNote, error) {
	out := map[int64]RunNote{}
	times := func(query string, set func(n *RunNote, at time.Time)) error {
		rows, err := s.db.Query(query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var at time.Time
			if err := rows.Scan(&id, &at); err != nil {
				return err
			}
			n := out[id]
			set(&n, at)
			out[id] = n
		}
		return rows.Err()
	}
	if err := times(`SELECT id, approval_deadline FROM runs WHERE state='blocked' AND approval_deadline IS NOT NULL`,
		func(n *RunNote, at time.Time) { n.ApproveBy = &at }); err != nil {
		return nil, err
	}
	if err := times(`SELECT sr.run_id, i.parked_until FROM step_items i
		JOIN step_runs sr ON sr.id = i.step_run_id JOIN runs r ON r.id = sr.run_id
		WHERE r.state='running' AND i.state='waiting' AND i.parked_until IS NOT NULL`,
		func(n *RunNote, at time.Time) {
			if n.WaitsUntil == nil || at.After(*n.WaitsUntil) {
				n.WaitsUntil = &at
			}
		}); err != nil {
		return nil, err
	}
	parked, err := s.ParkedRuns()
	if err != nil {
		return nil, err
	}
	for _, p := range parked {
		if now.Sub(p.StartedAt) > maxAge {
			continue
		}
		n := out[p.ID]
		until := p.Until
		n.ContinuesAt = &until
		out[p.ID] = n
	}
	rows, err := s.db.Query(`SELECT resumed_from, max(id) FROM runs WHERE resumed_from IS NOT NULL GROUP BY resumed_from`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var from, by int64
		if err := rows.Scan(&from, &by); err != nil {
			return nil, err
		}
		n := out[from]
		n.ContinuedBy = by
		out[from] = n
	}
	return out, rows.Err()
}
