package gateway

import (
	"bonfire-api/internal/appctx"
	"bonfire-api/internal/errs"
	"bonfire-api/internal/httpio"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

var (
	errTicketInvalid = errs.InvalidArgument("GATEWAY_TICKET_FORMAT_INVALID", "Invalid ticket format.").
				WithDetails(errs.NewBadRequest(errs.NewFieldViolation(
			"ticket", "Invalid ticket.", "INVALID_TICKET",
		)))
	errUpgradeFailed = errs.Internal("GATEWAY_WS_UPGRADE_FAILED", "Websocket connection upgrade failed.")
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// HTTPHandler manages WebSocket connection upgrades, query verification, and client lifecycle registration.
type HTTPHandler struct {
	hub      *Hub
	ts       *TicketStore
	res      httpio.ErrorResponder
	bind     *httpio.Bind
	upgrader websocket.Upgrader
}

// NewHTTPHandler initializes and returns a new gateway HTTPHandler instance.
func NewHTTPHandler(hub *Hub, ts *TicketStore, res httpio.ErrorResponder, bind *httpio.Bind, allowedOrigins []string) *HTTPHandler {
	return &HTTPHandler{
		hub:      hub,
		ts:       ts,
		res:      res,
		bind:     bind,
		upgrader: websocket.Upgrader{CheckOrigin: originChecker(allowedOrigins)},
	}
}

// originChecker allows listed origins and non-browser clients, which send none.
func originChecker(allowed []string) func(*http.Request) bool {
	set := make(map[string]struct{}, len(allowed))
	for _, o := range allowed {
		set[strings.ToLower(strings.TrimRight(strings.TrimSpace(o), "/"))] = struct{}{}
	}

	return func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return true
		}
		_, ok := set[strings.ToLower(origin)]
		return ok
	}
}

func (h *HTTPHandler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/gateway/ws", h.res.HandlerFunc(h.ServeWS))
}

func (h *HTTPHandler) RegisterAuthenticatedRoutes(r chi.Router) {
	r.Post("/gateway/ticket", h.res.HandlerFunc(h.PrintTicket))
}

type PrintTicketResponse struct {
	Ticket uuid.UUID `json:"ticket"`
}

func (h *HTTPHandler) PrintTicket(w http.ResponseWriter, r *http.Request) error {
	claims, err := appctx.GetClaims(r.Context())
	if err != nil {
		return err
	}

	ticket, err := h.ts.printTicket(r.Context(), claims.UserID, claims.SessionID)
	if err != nil {
		return err
	}

	httpio.RespondOK(w, r, PrintTicketResponse{Ticket: ticket})
	return nil
}

// ServeWSQuery defines the required query parameters extracted during the WebSocket handshake.
type ServeWSQuery struct {
	Ticket   string `query:"ticket" validate:"required"`
	Presence string `query:"presence" validate:"required"`
}

// ServeWS validates incoming query parameters, punches the connection ticket, upgrades the HTTP
// connection to a WebSocket, and registers the active client with the hub.
func (h *HTTPHandler) ServeWS(w http.ResponseWriter, r *http.Request) error {
	var query ServeWSQuery
	if err := h.bind.Query(r, &query); err != nil {
		return err
	}

	ticket, err := uuid.Parse(query.Ticket)
	if err != nil {
		return errTicketInvalid.WithCause(err)
	}

	presence, err := ParsePresenceString(query.Presence)
	if err != nil {
		return err
	}

	userID, sessionID, err := h.ts.punchTicket(r.Context(), ticket)
	if err != nil {
		return err
	}

	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		slog.WarnContext(r.Context(), "websocket upgrade failed", "error", err)
		return nil
	}

	client := h.hub.newClient(userID, sessionID, conn)
	if err := h.hub.queueRegister(client, presence); err != nil {
		slog.DebugContext(r.Context(), "websocket registration rejected", "error", err)
		return nil
	}
	client.run()

	return nil
}
