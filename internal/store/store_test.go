package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "cadence.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenCreatesSchema(t *testing.T) {
	s := openTemp(t)
	for _, table := range []string{"runs", "step_runs", "step_items", "workflow_locks", "cache_entries"} {
		var n int
		if err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil {
			t.Fatalf("query: %v", err)
		}
		if n != 1 {
			t.Errorf("table %q missing", table)
		}
	}
}

func TestOpenIsIdempotent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cadence.db")
	s1, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	s1.Close()
	s2, err := Open(p)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer s2.Close()
	var n int
	if err := s2.db.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != migrationCount() {
		t.Errorf("applied %d migrations, want %d", n, migrationCount())
	}
}

func TestRunLifecycle(t *testing.T) {
	s := openTemp(t)
	r := &Run{Workflow: "wf", WorkflowHash: "h1", State: StateRunning, RunDir: "/tmp/r", Trigger: "manual", StartedAt: time.Now()}
	if err := s.CreateRun(r); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if r.ID == 0 {
		t.Fatal("CreateRun did not set an id")
	}
	end := time.Now()
	r.State, r.EndedAt = StateSucceeded, &end
	if err := s.UpdateRun(r); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	got, err := s.GetRun(r.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.State != StateSucceeded || got.EndedAt == nil {
		t.Errorf("round trip lost state: %+v", got)
	}
	runs, err := s.ListRuns("wf", 10)
	if err != nil || len(runs) != 1 {
		t.Errorf("ListRuns = %v, %v", runs, err)
	}
}

func TestStateRoundTrip(t *testing.T) {
	s := openTemp(t)
	for _, st := range AllStates() {
		r := &Run{Workflow: "wf", WorkflowHash: "h", State: st, RunDir: "/d", Trigger: "manual", StartedAt: time.Now()}
		if err := s.CreateRun(r); err != nil {
			t.Fatalf("CreateRun(%s): %v", st, err)
		}
		got, err := s.GetRun(r.ID)
		if err != nil {
			t.Fatalf("GetRun(%s): %v", st, err)
		}
		if got.State != st {
			t.Errorf("state %q came back as %q", st, got.State)
		}
	}
}

func TestRunTreeReturnsStepsAndItems(t *testing.T) {
	s := openTemp(t)
	r := &Run{Workflow: "wf", WorkflowHash: "h", State: StateRunning, RunDir: "/d", Trigger: "manual", StartedAt: time.Now()}
	s.CreateRun(r)

	sr := &StepRun{RunID: r.ID, StepID: "analyse", State: StateRunning}
	if err := s.CreateStepRun(sr); err != nil {
		t.Fatalf("CreateStepRun: %v", err)
	}
	for i := 0; i < 3; i++ {
		it := &StepItem{StepRunID: sr.ID, Index: i, State: StateSucceeded, Result: "r"}
		if err := s.CreateItem(it); err != nil {
			t.Fatalf("CreateItem: %v", err)
		}
	}
	tree, err := s.RunTree(r.ID)
	if err != nil {
		t.Fatalf("RunTree: %v", err)
	}
	if len(tree.Steps) != 1 {
		t.Fatalf("got %d steps, want 1", len(tree.Steps))
	}
	if len(tree.Steps[0].Items) != 3 {
		t.Errorf("got %d items, want 3", len(tree.Steps[0].Items))
	}
	if tree.Run.Workflow != "wf" {
		t.Errorf("tree.Run not populated")
	}
}

func TestItemStoresTokensAndCostAndOutputs(t *testing.T) {
	s := openTemp(t)
	r := &Run{Workflow: "wf", WorkflowHash: "h", State: StateRunning, RunDir: "/d", Trigger: "manual", StartedAt: time.Now()}
	s.CreateRun(r)
	sr := &StepRun{RunID: r.ID, StepID: "a", State: StateRunning}
	s.CreateStepRun(sr)

	it := &StepItem{
		StepRunID: sr.ID, Index: 0, State: StateSucceeded,
		InputTokens: 111, OutputTokens: 222, CostUSD: 0.0123,
		Outputs: map[string]any{"verdict": "undervalued"},
	}
	if err := s.CreateItem(it); err != nil {
		t.Fatalf("CreateItem: %v", err)
	}
	tree, _ := s.RunTree(r.ID)
	got := tree.Steps[0].Items[0]
	if got.InputTokens != 111 || got.OutputTokens != 222 || got.CostUSD != 0.0123 {
		t.Errorf("tokens/cost lost: %+v", got)
	}
	if got.Outputs["verdict"] != "undervalued" {
		t.Errorf("outputs lost: %+v", got.Outputs)
	}
}

func TestAcquireLockIsExclusive(t *testing.T) {
	s := openTemp(t)
	ok, err := s.AcquireWorkflowLock("wf", 1)
	if err != nil || !ok {
		t.Fatalf("first acquire = %v, %v", ok, err)
	}
	ok, err = s.AcquireWorkflowLock("wf", 2)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Error("second acquire succeeded while the first still holds the lock")
	}
}

func TestReleaseLockAllowsReacquire(t *testing.T) {
	s := openTemp(t)
	s.AcquireWorkflowLock("wf", 1)
	if err := s.ReleaseWorkflowLock("wf"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	ok, err := s.AcquireWorkflowLock("wf", 2)
	if err != nil || !ok {
		t.Errorf("reacquire = %v, %v", ok, err)
	}
}

func TestLocksAreIndependentPerWorkflow(t *testing.T) {
	s := openTemp(t)
	s.AcquireWorkflowLock("a", 1)
	ok, err := s.AcquireWorkflowLock("b", 2)
	if err != nil || !ok {
		t.Errorf("unrelated workflow blocked: %v, %v", ok, err)
	}
}

// A lock left by a process that no longer exists is taken over, and the run
// that process left open is closed so it can be resumed.
func TestLockOfVanishedProcessIsTakenOver(t *testing.T) {
	s := openTemp(t)
	run := &Run{Workflow: "wf", State: StateRunning, RunDir: "d", StartedAt: time.Now()}
	if err := s.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	done := &StepRun{RunID: run.ID, StepID: "done", State: StateSucceeded, StartedAt: &now}
	open := &StepRun{RunID: run.ID, StepID: "open", State: StateRunning, StartedAt: &now}
	s.CreateStepRun(done)
	s.CreateStepRun(open)
	item := &StepItem{StepRunID: open.ID, State: StateWaiting, StartedAt: &now}
	s.CreateItem(item)

	if ok, _ := s.AcquireWorkflowLock("wf", run.ID); !ok {
		t.Fatal("first acquire failed")
	}
	if ok, _ := s.AcquireWorkflowLock("wf", 2); ok {
		t.Fatal("lock of a live holder was taken over")
	}

	s.HolderGone = func(int, time.Time) bool { return true }
	ok, err := s.AcquireWorkflowLock("wf", 2)
	if err != nil || !ok {
		t.Fatalf("acquire after the holder vanished = %v, %v; want true", ok, err)
	}

	got, _ := s.GetRun(run.ID)
	if got.State != StateFailed || got.Error != InterruptedNote || got.EndedAt == nil {
		t.Errorf("interrupted run = %q %q, want failed with the interrupted note", got.State, got.Error)
	}
	tree, _ := s.RunTree(run.ID)
	for _, st := range tree.Steps {
		switch st.StepID {
		case "done":
			if st.State != StateSucceeded {
				t.Errorf("finished step became %q; it must stay succeeded so --resume inherits it", st.State)
			}
		case "open":
			if st.State != StateCancelled || st.Items[0].State != StateCancelled {
				t.Errorf("open step = %q, item = %q; want both cancelled", st.State, st.Items[0].State)
			}
		}
	}
}

func TestProcessGone(t *testing.T) {
	if processGone(os.Getpid(), time.Now()) {
		t.Error("the current process was reported gone")
	}
	if processGone(0, time.Now()) {
		t.Error("an unrecorded holder was reported gone")
	}
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skip("cannot run a child process")
	}
	if !processGone(cmd.Process.Pid, time.Now()) {
		t.Error("an exited process was not reported gone")
	}
	// A live process that started after the lock was taken is a reused pid.
	sleeper := exec.Command("sleep", "30")
	if err := sleeper.Start(); err != nil {
		t.Skip("cannot start a child process")
	}
	defer sleeper.Process.Kill()
	if processGone(sleeper.Process.Pid, time.Now().Add(time.Minute)) {
		t.Error("a live holder was reported gone")
	}
	if !processGone(sleeper.Process.Pid, time.Now().Add(-time.Hour)) {
		t.Error("a pid reused after the lock was taken was not reported gone")
	}
}

func TestRunSummariesAddUpUsageAndNameHarnesses(t *testing.T) {
	s := openTemp(t)
	now := time.Now()
	run := &Run{Workflow: "wf", State: StateSucceeded, RunDir: "d", StartedAt: now}
	s.CreateRun(run)
	step := &StepRun{RunID: run.ID, StepID: "a", State: StateSucceeded, StartedAt: &now}
	s.CreateStepRun(step)
	s.CreateItem(&StepItem{StepRunID: step.ID, Index: 0, State: StateSucceeded, Harness: "shell"})
	s.CreateItem(&StepItem{StepRunID: step.ID, Index: 1, State: StateFailed, Harness: "claude", Model: "haiku",
		InputTokens: 10, OutputTokens: 20, CacheReadTokens: 300, CacheWriteTokens: 4000, CostUSD: 0.5, Turns: 3})
	// An item recorded before harnesses were tracked is told apart by
	// whether it used any tokens.
	s.CreateItem(&StepItem{StepRunID: step.ID, Index: 2, State: StateWaiting, InputTokens: 1, CostUSD: 0.25})

	sums, err := s.RunSummaries()
	if err != nil {
		t.Fatal(err)
	}
	got := sums[run.ID]
	if got.Items != 3 || got.Failed != 1 || got.Waiting != 1 {
		t.Errorf("items/failed/waiting = %d/%d/%d, want 3/1/1", got.Items, got.Failed, got.Waiting)
	}
	if got.TotalTokens() != 4331 || got.CostUSD != 0.75 {
		t.Errorf("tokens = %d, cost = %v; want 4331 and 0.75", got.TotalTokens(), got.CostUSD)
	}
	if strings.Join(got.Harnesses, ",") != "claude,shell" || strings.Join(got.Models, ",") != "haiku" {
		t.Errorf("harnesses = %v, models = %v", got.Harnesses, got.Models)
	}

	tree, _ := s.RunTree(run.ID)
	if it := tree.Steps[0].Items[1]; it.CacheWriteTokens != 4000 || it.Turns != 3 || it.Model != "haiku" {
		t.Errorf("item did not round-trip its usage: %+v", it)
	}
}

func TestRunRemembersWhereItWasStarted(t *testing.T) {
	s := openTemp(t)
	r := &Run{Workflow: "w", State: StateRunning, Trigger: "schedule", Origin: OriginDaemonService, PID: 4242, StartedAt: time.Now()}
	if err := s.CreateRun(r); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRun(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Origin != OriginDaemonService || got.PID != 4242 {
		t.Errorf("origin = %q, pid = %d; want %q and 4242", got.Origin, got.PID, OriginDaemonService)
	}
	s.HolderGone = func(pid int, _ time.Time) bool { return pid == 4242 }
	if s.RunAlive(*got) {
		t.Error("a run whose process is gone is reported alive")
	}
	if !s.RunAlive(Run{}) {
		t.Error("a run with no recorded process is reported dead")
	}
}

func TestDaemonsListsOnlySchedulersStillRunning(t *testing.T) {
	s := openTemp(t)
	gone := map[int]bool{}
	s.HolderGone = func(pid int, _ time.Time) bool { return gone[pid] }
	now := time.Now()
	for _, d := range []Daemon{
		{PID: 10, Origin: OriginDaemonTerminal, Dir: "/w", StartedAt: now.Add(-time.Hour)},
		{PID: 11, Origin: OriginDaemonService, Dir: "/w", StartedAt: now},
	} {
		if err := s.RegisterDaemon(d); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := s.Daemons()
	if err != nil || len(ds) != 2 || ds[0].PID != 10 || ds[1].Origin != OriginDaemonService {
		t.Fatalf("daemons = %+v, %v; want both, oldest first", ds, err)
	}
	gone[10] = true // killed without a chance to say so
	if ds, _ = s.Daemons(); len(ds) != 1 || ds[0].PID != 11 {
		t.Fatalf("daemons = %+v; want only the one still running", ds)
	}
	gone[10] = false
	if ds, _ = s.Daemons(); len(ds) != 1 {
		t.Errorf("a scheduler that died is listed again: %+v", ds)
	}
	if err := s.UnregisterDaemon(11); err != nil {
		t.Fatal(err)
	}
	if ds, _ = s.Daemons(); len(ds) != 0 {
		t.Errorf("daemons = %+v after the last one stopped", ds)
	}
}

func TestSweepClosesRunsWhoseProcessIsGone(t *testing.T) {
	s := openTemp(t)
	dead := map[int]bool{111: true}
	s.HolderGone = func(pid int, _ time.Time) bool { return dead[pid] }
	now := time.Now()
	mk := func(wf string, pid int, state State) *Run {
		r := &Run{Workflow: wf, State: state, PID: pid, StartedAt: now}
		if err := s.CreateRun(r); err != nil {
			t.Fatal(err)
		}
		sr := &StepRun{RunID: r.ID, StepID: "a", State: StateRunning, StartedAt: &now}
		if err := s.CreateStepRun(sr); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateItem(&StepItem{StepRunID: sr.ID, State: StateWaiting, StartedAt: &now}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	gone := mk("release", 111, StateRunning)
	live := mk("release", 222, StateRunning) // same workflow, another process, still going
	old := mk("legacy", 0, StateRunning)     // from before processes were recorded
	if _, err := s.db.Exec(`INSERT INTO workflow_locks (workflow, run_id, acquired_at, pid) VALUES ('release', ?, ?, 111)`, gone.ID, now); err != nil {
		t.Fatal(err)
	}

	swept, err := s.SweepInterrupted()
	if err != nil || len(swept) != 1 || swept[0].ID != gone.ID {
		t.Fatalf("swept = %+v, %v; want only run %d", swept, err, gone.ID)
	}
	tree, _ := s.RunTree(gone.ID)
	if tree.Run.State != StateFailed || tree.Run.Error != InterruptedNote || tree.Run.EndedAt == nil ||
		tree.Steps[0].State != StateCancelled || tree.Steps[0].Items[0].State != StateCancelled {
		t.Errorf("the dead run was not closed: run=%s %q step=%s item=%s", tree.Run.State, tree.Run.Error, tree.Steps[0].State, tree.Steps[0].Items[0].State)
	}
	for _, r := range []*Run{live, old} {
		if tr, _ := s.RunTree(r.ID); tr.Run.State != StateRunning || tr.Steps[0].Items[0].State != StateWaiting {
			t.Errorf("run %d of %s was closed though nothing says its process is gone", r.ID, r.Workflow)
		}
	}
	if ok, _ := s.AcquireWorkflowLock("release", 99); !ok {
		t.Error("the dead run's lock was not freed")
	}
	if again, _ := s.SweepInterrupted(); len(again) != 0 {
		t.Errorf("a second sweep closed %d more runs", len(again))
	}
}

func TestRunNotesOfAnEmptyStore(t *testing.T) {
	st := openTemp(t)
	notes, err := st.RunNotes(time.Now(), time.Hour)
	if err != nil || len(notes) != 0 {
		t.Fatalf("notes = %v, err = %v", notes, err)
	}
}
