package main

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/hacKarim/cadence/internal/sandbox"
	"github.com/hacKarim/cadence/internal/tui"
)

func cmdTUI(stderr io.Writer) int {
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
	if err := tui.Run(st, sb.Name(), sb.Enforced(), dir, ctl); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	return 0
}
