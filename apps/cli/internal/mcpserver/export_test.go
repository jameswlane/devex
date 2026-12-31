package mcpserver

import (
	"context"
	"time"
)

// SetRequestTimer lets a spec advance the request deadline at a known event.
func (o *Options) SetRequestTimer(timer func(context.Context, time.Duration) (context.Context, context.CancelFunc)) {
	o.withTimeout = timer
}
