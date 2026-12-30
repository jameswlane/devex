package undo

import (
	"os"
	"time"
)

// SetLockTimeout overrides the undo history lock timeout for tests and returns
// a restore function.
func SetLockTimeout(d time.Duration) (restore func()) {
	previous := lockTimeout
	lockTimeout = d
	return func() { lockTimeout = previous }
}

// FreezeClock makes undo operation IDs and timestamps use t, and returns a
// restore function.
func FreezeClock(t time.Time) (restore func()) {
	previous := now
	now = func() time.Time { return t }
	return func() { now = previous }
}

// OnHistoryWrite replaces the undo history write function and returns a restore
// function.
func OnHistoryWrite(fn func(file *os.File, data []byte) error) (restore func()) {
	previous := writeHistoryData
	writeHistoryData = fn
	return func() { writeHistoryData = previous }
}

// AfterUndoRestore runs fn after UndoOperation finishes restoring and before it
// locks and updates the history, and returns a restore function.
func AfterUndoRestore(fn func()) (restore func()) {
	previous := afterUndoRestore
	afterUndoRestore = fn
	return func() { afterUndoRestore = previous }
}
