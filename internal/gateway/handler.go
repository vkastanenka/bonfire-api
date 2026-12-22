package gateway

import (
	"bonfire-api/internal/appctx"
	"bonfire-api/internal/errs"
	"bonfire-api/internal/httpio"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

var (
	ErrTicketInvalid = errs.InvalidArgument("TICKET_FORMAT_INVALID", "Invalid ticket format.").
				WithDetails(errs.NewBadRequest(errs.NewFieldViolation(
			"ticket", "Invalid ticket.", "INVALID_TICKET",
		)))
	ErrWSUpgradeFailed = errs.Internal("WS_UPGRADE_FAILED", "Websocket connection upgrade failed.")
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// Handler manages WebSocket connection upgrades, query verification, and client lifecycle registration.
type Handler struct {
	hub     *Hub
	service *Service
	res     httpio.ErrorResponder
	bind    *httpio.Bind
}

// NewHandler initializes and returns a new gateway Handler instance.
func NewHandler(hub *Hub, service *Service, res httpio.ErrorResponder, bind *httpio.Bind) *Handler {
	return &Handler{
		hub:     hub,
		service: service,
		res:     res,
		bind:    bind,
	}
}

func (h *Handler) RegisterPublicRoutes(r chi.Router) {
	r.Get("/gateway/ws", h.res.HandlerFunc(h.ServeWS))
}

func (h *Handler) RegisterAuthenticatedRoutes(r chi.Router) {
	r.Post("/gateway/ticket", h.res.HandlerFunc(h.PrintTicket))
}

type PrintTicketResponse struct {
	Ticket uuid.UUID `json:"ticket"`
}

func (h *Handler) PrintTicket(w http.ResponseWriter, r *http.Request) error {
	claims, err := appctx.GetClaims(r.Context())
	if err != nil {
		return err
	}

	ticket, err := h.service.PrintTicket(r.Context(), PrintTicketParams{
		UserID:    claims.UserID,
		SessionID: claims.SessionID,
	})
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
func (h *Handler) ServeWS(w http.ResponseWriter, r *http.Request) error {
	var query ServeWSQuery
	if err := h.bind.Query(r, &query); err != nil {
		return err
	}

	ticket, err := uuid.Parse(query.Ticket)
	if err != nil {
		return ErrTicketInvalid.WithCause(err)
	}

	presence, err := ParsePresenceString(query.Presence)
	if err != nil {
		return err
	}

	userID, sessionID, err := h.service.PunchTicket(r.Context(), ticket)
	if err != nil {
		return err
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return ErrWSUpgradeFailed.WithCause(err)
	}

	client := h.hub.NewClient(userID, sessionID, conn)
	h.hub.RegisterClient(client, presence)
	client.startPumps()

	return nil
}
