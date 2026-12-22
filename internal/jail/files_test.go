package jail

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func paths(fs []File) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Path)
	}
	return strings.Join(out, ",")
}

func TestChangesNameWhatAStepCreatedModifiedAndDeleted(t *testing.T) {
	j, err := Create(t.TempDir(), "step", 0)
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		p := filepath.Join(j.Work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("keep.txt", "same")
	write("edit.txt", "before")
	write("gone.txt", "bye")
	staged, err := j.RecordStaged()
	if err != nil {
		t.Fatal(err)
	}

	// While the step runs, a reader sees the directory as it is right now.
	write("out/report.md", "# hi")
	write("tmp/scratch", "not a result")
	live, ok := ReadChanges(j.Out)
	if !ok || live.Done || paths(live.Created) != "out/report.md" || len(live.Modified) != 0 {
		t.Fatalf("live changes = %+v, ok=%v; want only out/report.md created", live, ok)
	}

	write("edit.txt", "after, and longer")
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(j.Work, "keep.txt"), old, old) // touched, same size: still a change of the file
	os.Remove(filepath.Join(j.Work, "gone.txt"))
	if err := j.RecordChanges(staged); err != nil {
		t.Fatal(err)
	}
	// Nothing after the record counts: it describes the step, not the present.
	write("later.txt", "after the step")

	c, ok := ReadChanges(j.Out)
	if !ok || !c.Done {
		t.Fatalf("changes not recorded: %+v", c)
	}
	if paths(c.Staged) != "edit.txt,gone.txt,keep.txt" || paths(c.Created) != "out/report.md" ||
		paths(c.Modified) != "edit.txt,keep.txt" || paths(c.Deleted) != "gone.txt" {
		t.Errorf("staged=%s created=%s modified=%s deleted=%s", paths(c.Staged), paths(c.Created), paths(c.Modified), paths(c.Deleted))
	}
	if c.Created[0].Size != 4 {
		t.Errorf("created size = %d, want 4", c.Created[0].Size)
	}
	if _, ok := ReadChanges(filepath.Join(t.TempDir(), "work", "out")); ok {
		t.Error("an item that recorded nothing reports changes")
	}
	if WorkDirFor(j.Out) != j.Work {
		t.Errorf("WorkDirFor = %q, want %q", WorkDirFor(j.Out), j.Work)
	}
}
