// Package keepawake stops a Mac from going to sleep while DevEx installs
// something. On other systems it does nothing.
//
// Each install path opens a run with NewRun and closes it when it returns. The
// code that is about to install something calls Start, so a preview, or a run
// that finds everything installed, never holds the Mac awake.
package keepawake

import (
	"context"
	"sync"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/log"
)

// Setting is the configuration key that turns keep-awake off when false.
// Its environment variable is DEVEX_KEEP_AWAKE.
const Setting = "keep_awake"

// hold keeps the computer awake until the returned func is called. It is nil
// where DevEx does not do that.
var hold func(context.Context) (release func(), err error)

type runKey struct{}

type run struct {
	mu      sync.Mutex
	settled bool // Start was called, or the run ended
	release func()
}

// NewRun returns a context whose Start calls share one hold, and a func that
// ends the hold. A run inside another run joins the outer one, which then
// decides when the hold ends.
func NewRun(ctx context.Context) (context.Context, func()) {
	if _, ok := ctx.Value(runKey{}).(*run); ok {
		return ctx, func() {}
	}
	r := &run{}
	return context.WithValue(ctx, runKey{}, r), r.end
}

// Start keeps the computer awake until the run in ctx ends. Only the first call
// in a run has an effect. A failure is logged and never stops the install.
func Start(ctx context.Context) {
	r, ok := ctx.Value(runKey{}).(*run)
	if !ok || hold == nil || ctx.Err() != nil || !viper.GetBool(Setting) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.settled {
		return
	}
	r.settled = true
	release, err := hold(ctx)
	if err != nil {
		log.Warn("Could not keep the Mac awake; it may go to sleep during the install", "error", err)
		return
	}
	r.release = release
}

func (r *run) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settled = true
	if r.release != nil {
		r.release()
		r.release = nil
	}
}

// RecordForTesting turns keep-awake on and replaces the system's way to do it:
// record gets "awake" when a hold starts and "released" when it ends. The
// returned func restores the original.
func RecordForTesting(record func(event string)) (restore func()) {
	oldHold, oldSetting := hold, viper.Get(Setting)
	viper.Set(Setting, true)
	hold = func(context.Context) (func(), error) {
		record("awake")
		return func() { record("released") }, nil
	}
	return func() {
		hold = oldHold
		viper.Set(Setting, oldSetting)
	}
}
