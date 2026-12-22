//go:build unix

package store

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// processGone reports whether the process that took a lock at the given time
// no longer exists. A pid alone is not enough: after a reboot the number is
// handed to something else, so a live process that started after the lock was
// taken is a different process, and the holder is gone.
func processGone(pid int, acquired time.Time) bool {
	if pid <= 0 {
		// Zero is a lock written before holders were recorded. Nothing can
		// be said about it, so it is left alone.
		return false
	}
	// This process's own pid is compared like any other: in a container the
	// scheduler is pid 1 every time it starts, and what its predecessor left
	// behind carries the same number.
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	started, ok := processStart(pid)
	if !ok {
		return false
	}
	return started.After(acquired.Add(2 * time.Second))
}

// processStart asks ps when a process started. Both the macOS and the Linux
// ps print lstart in the C locale's ctime layout.
func processStart(pid int) (time.Time, bool) {
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return time.Time{}, false
	}
	fields := strings.Join(strings.Fields(string(out)), " ")
	t, err := time.ParseInLocation("Mon Jan 2 15:04:05 2006", fields, time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
