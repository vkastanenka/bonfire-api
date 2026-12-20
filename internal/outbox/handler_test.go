package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

var errBoom = errors.New("boom")

func TestBindHandler_DecodesPayloadAndPassesContext(t *testing.T) {
	t.Parallel()

	type payload struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	type ctxKey struct{}

	var (
		got    payload
		gotCtx context.Context
	)
	h := BindHandler(func(ctx context.Context, p payload) error {
		got, gotCtx = p, ctx
		return nil
	})

	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")
	err := h(ctx, []byte(`{"id":7,"name":"bf"}`))

	require.NoError(t, err)
	require.Equal(t, payload{ID: 7, Name: "bf"}, got)
	require.Equal(t, "marker", gotCtx.Value(ctxKey{}))
}

func TestBindHandler_UndecodablePayloadIsInvalidAndSkipsHandler(t *testing.T) {
	t.Parallel()

	type payload struct {
		ID int `json:"id"`
	}

	for name, raw := range map[string]string{
		"not json":   `not json`,
		"wrong type": `{"id":"seven"}`,
		"empty":      ``,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			called := false
			h := BindHandler(func(context.Context, payload) error {
				called = true
				return nil
			})

			err := h(context.Background(), []byte(raw))

			require.ErrorIs(t, err, ErrInvalidHandlerPayload)
			require.False(t, called, "the handler must not see an undecodable payload")
		})
	}
}

func TestBindHandler_KeepsTheDecodeCause(t *testing.T) {
	t.Parallel()

	type payload struct {
		ID int `json:"id"`
	}
	h := BindHandler(func(context.Context, payload) error { return nil })

	err := h(context.Background(), []byte(`{"id":"seven"}`))

	var typeErr *json.UnmarshalTypeError
	require.ErrorAs(t, err, &typeErr)
}

func TestBindHandler_HandlerErrorsPassThrough(t *testing.T) {
	t.Parallel()

	type payload struct {
		ID int `json:"id"`
	}
	h := BindHandler(func(context.Context, payload) error { return errBoom })

	err := h(context.Background(), []byte(`{"id":1}`))

	require.ErrorIs(t, err, errBoom)
	require.NotErrorIs(t, err, ErrInvalidHandlerPayload)
}
