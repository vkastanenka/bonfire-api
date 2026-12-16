package outbox_test

import (
	"context"
	"testing"

	"bonfire-api/internal/outbox"
)

func mustPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s did not panic", name)
		}
	}()
	fn()
}

func noopHandler(context.Context, []byte) error { return nil }

func TestWorkerRegistration_DuplicateHandlerPanics(t *testing.T) {
	w := outbox.NewWorker(nil, outbox.Config{})
	w.RegisterHandler("x", noopHandler)
	mustPanic(t, "duplicate RegisterHandler", func() { w.RegisterHandler("x", noopHandler) })
}

func TestWorkerRegistration_StartWithoutHandlersPanics(t *testing.T) {
	w := outbox.NewWorker(nil, outbox.Config{})
	mustPanic(t, "Start with no handlers", func() { w.Start(context.Background()) })
}
