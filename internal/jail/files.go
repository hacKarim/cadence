package jail

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// File is one file of a step's working directory, by its path relative to it.
type File struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"` // nanoseconds, to tell a rewrite from a file left alone
}

// Changes is what a step did to its working directory: the files it was
// given, and the ones it created, modified and deleted. Done is false while
// the step is still running, when only Staged is known.
type Changes struct {
	Done     bool   `json:"done"`
	Staged   []File `json:"staged"`
	Created  []File `json:"created"`
	Modified []File `json:"modified"`
	Deleted  []File `json:"deleted"`
}

// maxTracked bounds how many files of one working directory are tracked. A
// step given a whole project still gets an answer in bounded time and space.
const maxTracked = 5000

const changesFile = "files.json"

// WorkDirFor returns the working directory of an item, given the output
// directory recorded in the store.
func WorkDirFor(outDir string) string {
	if outDir == "" {
		return ""
	}
	return filepath.Dir(outDir) // <root>/work/out -> <root>/work
}

// ListFiles lists the regular files under a working directory, sorted by
// path. The step's private temp directory is left out: what a step leaves
// there is scratch, not a result.
func ListFiles(work string) []File {
	var out []File
	_ = filepath.WalkDir(work, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: skip it, keep going
		}
		rel, _ := filepath.Rel(work, p)
		if d.IsDir() {
			if rel == "tmp" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if len(out) >= maxTracked {
			return filepath.SkipAll
		}
		out = append(out, File{Path: filepath.ToSlash(rel), Size: info.Size(), Mtime: info.ModTime().UnixNano()})
		return nil
	})
	sort.Slice(out, func(i, k int) bool { return out[i].Path < out[k].Path })
	return out
}

// Diff compares a working directory as it was staged with how it is now.
func Diff(staged, now []File) Changes {
	c := Changes{Staged: staged}
	before := map[string]File{}
	for _, f := range staged {
		before[f.Path] = f
	}
	seen := map[string]bool{}
	for _, f := range now {
		seen[f.Path] = true
		old, had := before[f.Path]
		switch {
		case !had:
			c.Created = append(c.Created, f)
		case old.Size != f.Size || old.Mtime != f.Mtime:
			c.Modified = append(c.Modified, f)
		}
	}
	for _, f := range staged {
		if !seen[f.Path] {
			c.Deleted = append(c.Deleted, f)
		}
	}
	return c
}

func (j *Jail) writeChanges(c Changes) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(j.Meta, changesFile), b, 0o600)
}

// RecordStaged notes what the working directory holds before the step runs,
// and returns it for RecordChanges.
func (j *Jail) RecordStaged() ([]File, error) {
	staged := ListFiles(j.Work)
	return staged, j.writeChanges(Changes{Staged: staged})
}

// RecordChanges notes what the step did to its working directory.
func (j *Jail) RecordChanges(staged []File) error {
	c := Diff(staged, ListFiles(j.Work))
	c.Done = true
	return j.writeChanges(c)
}

// ReadChanges returns what an item did to its working directory, given the
// output directory recorded in the store. For an item still running it
// compares the directory as it is now. ok is false for an item that recorded
// nothing: one that never ran, or ran before changes were recorded.
func ReadChanges(outDir string) (c Changes, ok bool) {
	if outDir == "" {
		return c, false
	}
	b, err := os.ReadFile(filepath.Join(MetaDirFor(outDir), changesFile))
	if err != nil || json.Unmarshal(b, &c) != nil {
		return Changes{}, false
	}
	if !c.Done {
		c = Diff(c.Staged, ListFiles(WorkDirFor(outDir)))
	}
	return c, true
}
