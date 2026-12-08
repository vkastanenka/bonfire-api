package httpio

// const (
// 	contentTypeJSON       = "application/json"
// 	maxPoolBufferCapacity = 64 * 1024
// )

// var bufferPool = sync.Pool{
// 	New: func() any {
// 		return bytes.NewBuffer(make([]byte, 0, 2048))
// 	},
// }

// // Responder writes JSON responses and formats errors as AIP-193 payloads.
// type Responder struct {
// 	Formatter errs.ResponseFormatter
// }

// var defaultResponder = Responder{
// 	Formatter: errs.ResponseFormatter{},
// }

// // RespondOK writes a 200 OK JSON response.
// func RespondOK[T any](w http.ResponseWriter, r *http.Request, data T) {
// 	writeJSON(w, r, http.StatusOK, data)
// }

// // RespondCreated writes a 201 Created JSON response.
// func RespondCreated[T any](w http.ResponseWriter, r *http.Request, data T) {
// 	writeJSON(w, r, http.StatusCreated, data)
// }

// // RespondNoContent writes a 204 No Content response.
// func RespondNoContent(w http.ResponseWriter) {
// 	w.WriteHeader(http.StatusNoContent)
// }

// // ToHTTPErr converts an error-returning handler into an http.HandlerFunc using
// // the default Responder.
// func ToHTTPErr(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
// 	return defaultResponder.HandlerFunc(h)
// }

// // HandlerFunc converts an error-returning handler into an http.HandlerFunc.
// func (res Responder) HandlerFunc(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
// 	return func(w http.ResponseWriter, r *http.Request) {
// 		if err := h(w, r); err != nil {
// 			res.RespondError(w, r, err)
// 		}
// 	}
// }

// // RespondError logs err and writes an AIP-193 JSON error response.
// func (res Responder) RespondError(w http.ResponseWriter, r *http.Request, err error) {
// 	ctx := r.Context()

// 	if errors.Is(err, context.Canceled) && errs.As(err) == nil {
// 		slog.WarnContext(ctx, "client canceled request mid-flight",
// 			"http.method", r.Method,
// 			"http.path", r.URL.Path,
// 		)
// 		return
// 	}

// 	e := errs.From(err)
// 	if e == nil {
// 		return
// 	}

// 	requestID := middleware.GetReqID(ctx)
// 	payload := res.Formatter.Format(e, requestID)

// 	logError(r, e, payload.Error.Code, requestID)
// 	writeJSON(w, r, payload.Error.Code, payload)
// }

// func logError(r *http.Request, e *errs.Error, httpCode int, requestID string) {
// 	level := slog.LevelInfo
// 	if httpCode >= 500 {
// 		level = slog.LevelError
// 	} else if httpCode >= 400 {
// 		level = slog.LevelWarn
// 	}

// 	attrs := []any{
// 		"http.method", r.Method,
// 		"http.path", r.URL.Path,
// 		"http.status_code", httpCode,
// 		"error", e,
// 	}
// 	if requestID != "" {
// 		attrs = append(attrs, "request_id", requestID)
// 	}

// 	slog.Log(r.Context(), level, "http request execution failed", attrs...)
// }

// func writeJSON(w http.ResponseWriter, r *http.Request, status int, data any) {
// 	ctx := r.Context()

// 	buf := bufferPool.Get().(*bytes.Buffer)
// 	buf.Reset()

// 	defer func() {
// 		if buf.Cap() <= maxPoolBufferCapacity {
// 			bufferPool.Put(buf)
// 		}
// 	}()

// 	if err := json.NewEncoder(buf).Encode(data); err != nil {
// 		slog.ErrorContext(ctx, "failed to encode json response payload",
// 			"error", err,
// 			"http.method", r.Method,
// 			"http.path", r.URL.Path,
// 		)

// 		w.Header().Set("Content-Type", contentTypeJSON)
// 		w.WriteHeader(http.StatusInternalServerError)
// 		_, _ = w.Write([]byte(`{"error":{"code":500,"message":"An unexpected error occurred during payload encoding.","status":"INTERNAL"}}`))
// 		return
// 	}

// 	w.Header().Set("Content-Type", contentTypeJSON)
// 	w.WriteHeader(status)
// 	_, _ = w.Write(buf.Bytes())
// }
