package httpio

import (
	"bonfire-api/internal/errs"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5/middleware"
)

const (
	contentTypeJSON       = "application/json"
	maxPoolBufferCapacity = 64 * 1024
)

var bufferPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 2048))
	},
}

// RespondOK writes a 200 OK JSON response.
func RespondOK[T any](w http.ResponseWriter, r *http.Request, data T) {
	writeJSON(w, r, http.StatusOK, data)
}

// RespondCreated writes a 201 Created JSON response.
func RespondCreated[T any](w http.ResponseWriter, r *http.Request, data T) {
	writeJSON(w, r, http.StatusCreated, data)
}

// RespondNoContent writes a 204 No Content response.
func RespondNoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

// errorResponse is the AIP-193 HTTP/JSON error envelope.
type errorResponse struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    int           `json:"code"` // HTTP status code
	Message string        `json:"message"`
	Status  string        `json:"status"` // canonical code name
	Details []errs.Detail `json:"details,omitempty"`
}

func newErrorResponse(s errs.Status) errorResponse {
	return errorResponse{Error: errorBody{
		Code:    s.Code.HTTPStatus(),
		Message: s.Message,
		Status:  s.Code.String(),
		Details: s.Details,
	}}
}

// ErrorResponder writes error responses. Construct it with NewErrorResponder.
type ErrorResponder struct {
	formatter errs.Formatter
}

// NewErrorResponder returns a ErrorResponder that formats errors with f.
func NewErrorResponder(f errs.Formatter) ErrorResponder {
	return ErrorResponder{formatter: f}
}

// HandlerFunc converts an error-returning handler into an http.HandlerFunc.
func (res ErrorResponder) HandlerFunc(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			res.Respond(w, r, err)
		}
	}
}

// Respond logs err and writes an AIP-193 JSON error response. A nil err
// is ignored.
func (res ErrorResponder) Respond(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	ctx := r.Context()

	// The client hung up, so there is nobody to respond to. An explicit
	// *errs.Error wrapping a cancellation is still handled as a real error.
	if errors.Is(err, context.Canceled) && errs.As(err) == nil {
		slog.WarnContext(ctx, "client canceled request mid-flight",
			"http.method", r.Method,
			"http.path", r.URL.Path,
		)
		return
	}

	e := errs.From(err)
	requestID := middleware.GetReqID(ctx)
	payload := newErrorResponse(res.formatter.Format(e, requestID))
	status := payload.Error.Code

	if d := e.RetryDelay(); d > 0 &&
		(status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable) {
		secs := d / time.Second
		if d%time.Second != 0 {
			secs++ // round up
		}
		w.Header().Set("Retry-After", strconv.FormatInt(int64(secs), 10))
	}

	logError(r, err, e, status, requestID)
	writeJSON(w, r, status, payload)
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, data any) {
	ctx := r.Context()

	buf := bufferPool.Get().(*bytes.Buffer)
	buf.Reset()

	defer func() {
		if buf.Cap() <= maxPoolBufferCapacity {
			bufferPool.Put(buf)
		}
	}()

	if err := json.NewEncoder(buf).Encode(data); err != nil {
		slog.ErrorContext(ctx, "failed to encode json response payload",
			"error", err,
			"http.method", r.Method,
			"http.path", r.URL.Path,
		)

		w.Header().Set("Content-Type", contentTypeJSON)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"code":500,"message":"An unexpected error occurred during payload encoding.","status":"INTERNAL"}}`))
		return
	}

	w.Header().Set("Content-Type", contentTypeJSON)
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func logError(r *http.Request, err error, e *errs.Error, status int, requestID string) {
	level := slog.LevelInfo
	switch {
	case status >= 500:
		level = slog.LevelError
	case status >= 400:
		level = slog.LevelWarn
	}

	attrs := []any{
		"http.method", r.Method,
		"http.path", r.URL.Path,
		"http.status_code", status,
		"error", e,
	}
	if requestID != "" {
		attrs = append(attrs, "request_id", requestID)
	}
	// Keep fmt.Errorf context added around an *errs.Error. Other errors are
	// already logged in full as error.cause.
	if errs.As(err) != nil && err != error(e) {
		attrs = append(attrs, "error.chain", err.Error())
	}

	slog.Log(r.Context(), level, "http request execution failed", attrs...)
}
