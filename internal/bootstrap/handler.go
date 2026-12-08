package bootstrap

import (
	"net/http"

	"bonfire-api/internal/appctx"
	"bonfire-api/internal/channel"
	"bonfire-api/internal/httpio"
	"bonfire-api/internal/relation"
	"bonfire-api/internal/user"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type Handler struct {
	service *Service
	bind    *httpio.Bind
}

func NewHandler(service *Service, bind *httpio.Bind) *Handler {
	return &Handler{
		service: service,
		bind:    bind,
	}
}

func (h *Handler) RegisterRoutes(r chi.Router) {
	r.Get("/bootstrap", httpio.ToHTTPErr(h.bootstrap))
}

type bootstrapResponse struct {
	Me             user.MeDTO              `json:"me"`
	Relations      []relation.DTO          `json:"relations"`
	Channels       []channel.MembershipDTO `json:"channels"`
	Peers          []user.PeerDTO          `json:"peers"`
	BlockedPeerIDs []uuid.UUID             `json:"blockedPeerIds"`
}

func (h *Handler) bootstrap(w http.ResponseWriter, r *http.Request) error {
	claims, err := appctx.GetClaims(r.Context())
	if err != nil {
		return err
	}

	result, err := h.service.Bootstrap(r.Context(), claims.UserID)
	if err != nil {
		return err
	}

	httpio.RespondOK(w, r, bootstrapResponse{
		Me:             user.NewMeDTO(result.Me),
		Relations:      relation.NewDTOs(result.Relations, claims.UserID),
		Channels:       channel.NewMembershipDTOs(result.Channels),
		Peers:          user.NewPeerDTOs(result.Peers),
		BlockedPeerIDs: result.BlockedPeerIDs,
	})
	return nil
}
