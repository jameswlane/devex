package systemduser

import "time"

func init() { startGrace = 0 }

// SetReactivateTimeout changes the limit and returns a function that restores it.
func SetReactivateTimeout(limit time.Duration) func() {
	old := reactivateTimeout
	reactivateTimeout = limit
	return func() { reactivateTimeout = old }
}
