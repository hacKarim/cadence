package main

import (
	"fmt"
	"io"
	"path/filepath"
	"strconv"

	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/tui"
)

// cmdTUI opens the interface; args may name a run to open it on
// (`cadence tui 13`), instead of following the newest run.
func cmdTUI(args []string, stderr io.Writer) int {
	var focus int64
	if len(args) > 0 {
		id, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || id <= 0 {
			fmt.Fprintf(stderr, "cadence tui: %q is not a run id\n", args[0])
			return 2
		}
		focus = id
	}
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(stderr, "open store: %v\n", err)
		return 1
	}
	defer st.Close()

	sb := sandbox.Detect()
	dir := filepath.Join(dataDir(), "workflows")
	ctl := tui.Control{
		StartScheduler: func() (string, error) { return startScheduler(dir) },
		StopScheduler:  stopScheduler,
		Approve:        approveDetached,
		Reject:         st.Reject,
	}
	if err := tui.Run(st, sb.Name(), sb.Enforced(), dir, ctl, focus); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	return 0
}
