package supervise

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"

	"bonfire-api/internal/utils"
)

// restartDelay is the pause before restarting a loop that panicked.
const restartDelay = time.Second

// Run runs loop until it returns normally or ctx is canceled, restarting it
// after a delay if it panics. logAttrs are added to the panic log. Only panics
// on loop's own goroutine are recovered; goroutines it starts must recover
// their own.
func Run(ctx context.Context, name string, loop func(context.Context), logAttrs ...any) {
	for ctx.Err() == nil {
		if !runRecovered(ctx, name, loop, logAttrs) {
			return
		}

		if !utils.SleepCtx(ctx, restartDelay) {
			return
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
				"restart_in", restartDelay,
			}, logAttrs...)
			slog.ErrorContext(ctx, "supervised loop panicked; restarting", attrs...)
		}
	}()

	loop(ctx)
	return false
}
