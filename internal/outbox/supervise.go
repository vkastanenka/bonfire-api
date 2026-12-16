package outbox

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"bonfire-api/internal/utils"
)

// loopRestartDelay is the pause before restarting a loop that panicked.
const loopRestartDelay = time.Second

// supervise runs loop until ctx is canceled, restarting it after a delay on
// panic. A normal return from loop exits immediately; only recovered panics
// trigger a restart. logAttrs are appended to the panic log (for example the
// owning worker's ID).
func supervise(ctx context.Context, name string, loop func(context.Context), logAttrs ...any) {
	for ctx.Err() == nil {
		if !runRecovered(ctx, name, loop, logAttrs) {
			return // loop returned normally, no restart needed
		}

		if !utils.SleepCtx(ctx, loopRestartDelay) {
			return // canceled during the restart delay
		}
	}
}

// runRecovered runs loop and reports whether it panicked.
func runRecovered(ctx context.Context, name string, loop func(context.Context), logAttrs []any) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true

			attrs := append([]any{
				"loop", name,
				"panic", r,
				"stack", string(debug.Stack()),
				"restart_in", loopRestartDelay,
			}, logAttrs...)
			slog.ErrorContext(ctx, "outbox loop panicked; restarting", attrs...)
		}
	}()

	loop(ctx)
	return false
}
