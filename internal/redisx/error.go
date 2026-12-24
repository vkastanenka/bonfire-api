package redisx

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"

	"bonfire-api/internal/errs"

	"github.com/redis/go-redis/v9"
)

var (
	// ErrMiss indicates a key was not found in Redis (maps from redis.Nil).
	// It is not meant for clients. Callers treat it as control flow or translate it
	// to a domain error. Its INTERNAL code makes an untranslated miss surface as a
	// logged 500 instead of a misleading 404.
	ErrMiss = errs.Internal("CACHE_MISS", "The requested cache entry was not found.")

	// ErrTimeout indicates a cache operation exceeded its deadline or pool wait
	// time (context.DeadlineExceeded, redis.ErrPoolTimeout, or network timeout).
	ErrTimeout = errs.DeadlineExceeded("CACHE_TIMEOUT", "Cache operation timed out.")

	// ErrCanceled indicates the caller's context canceled the cache operation
	// before it completed (context.Canceled).
	ErrCanceled = errs.Cancelled("CACHE_CANCELED", "Cache operation was canceled.")

	// ErrUnavailable indicates Redis cannot serve requests right now due to
	// connection, pool exhaustion, or transient server states (such as LOADING,
	// READONLY, CLUSTERDOWN, or OOM).
	ErrUnavailable = errs.Unavailable("CACHE_UNAVAILABLE", "Cache service is temporarily unavailable.")

	// ErrCorrupted indicates cached payload decoding or schema validation failed
	// and the entry cannot be trusted.
	ErrCorrupted = errs.Internal("CACHE_CORRUPTED", "Cached data has an unexpected shape.")

	// ErrInternal is the fallback error for unexpected Redis or mapping
	// failures that do not fit a more specific sentinel.
	ErrInternal = errs.Internal("CACHE_INTERNAL_ERROR", "An internal cache error occurred.")
)

// IsMiss reports whether err is a cache miss, raw or mapped. Because it walks
// the cause chain, it also matches a domain error that wraps a miss as its cause.
//
// A miss must never reach a client as is: the service layer translates it
// (for example to TICKET_INVALID) or falls back to the source of truth.
func IsMiss(err error) bool {
	return errors.Is(err, ErrMiss) || errors.Is(err, redis.Nil)
}

// MapError normalizes err into an *errs.Error with err as the cause. Nil errors
// and errors that already carry an *errs.Error are returned unchanged. A miss
// maps to ErrMiss and is never swallowed.
func MapError(err error) error {
	if err == nil || errs.As(err) != nil {
		return err
	}
	return classifyError(err).WithCause(err)
}

// classifyError selects the sentinel for a raw error. Cancellation and timeouts
// are checked before general availability failures, mirroring the database mapper.
func classifyError(err error) *errs.Error {
	var netErr net.Error
	switch {
	case errors.Is(err, redis.Nil):
		return ErrMiss
	case errors.Is(err, context.DeadlineExceeded):
		return ErrTimeout
	case errors.Is(err, context.Canceled):
		return ErrCanceled
	case errors.Is(err, redis.ErrPoolTimeout):
		return ErrTimeout
	case errors.As(err, &netErr) && netErr.Timeout():
		return ErrTimeout
	case isUnavailable(err):
		return ErrUnavailable
	default:
		return ErrInternal
	}
}

// transientErrorPrefixes are server reply prefixes that indicate the server is
// temporarily unable to serve the request rather than a bug in the caller.
var transientErrorPrefixes = []string{
	"LOADING ", "READONLY ", "CLUSTERDOWN ", "TRYAGAIN ", "MASTERDOWN ", "BUSY ", "OOM ",
}

func isUnavailable(err error) bool {
	var netErr net.Error
	if errors.Is(err, redis.ErrClosed) ||
		errors.Is(err, redis.ErrPoolExhausted) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &netErr) {
		return true
	}

	var rerr redis.Error // server error replies
	if errors.As(err, &rerr) {
		for _, p := range transientErrorPrefixes {
			if strings.HasPrefix(rerr.Error(), p) {
				return true
			}
		}
	}
	return false
}

// LogDegraded logs a cache failure that the caller is recovering from. Nil
// errors and misses are ignored, since a miss is normal control flow.
func LogDegraded(ctx context.Context, op string, err error) {
	if err == nil || IsMiss(err) {
		return
	}

	level := slog.LevelWarn
	switch errs.From(err).Code() {
	case errs.CodeCancelled:
		level = slog.LevelDebug
	case errs.CodeInternal:
		level = slog.LevelError
	}
	slog.Log(ctx, level, "cache operation failed, falling back", "op", op, "error", err)
}
