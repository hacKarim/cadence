//go:build !unix

package store

import "time"

// processGone cannot be answered portably here, so a held lock is always
// treated as live.
func processGone(pid int, acquired time.Time) bool { return false }
