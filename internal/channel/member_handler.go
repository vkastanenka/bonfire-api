package channel

import (
	"bonfire-api/internal/appctx"
	"bonfire-api/internal/httpio"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type MemberHandler struct {
	service *MemberService
	bind    *httpio.Bind
}

func NewMemberHandler(service *MemberService, bind *httpio.Bind) *MemberHandler {
	return &MemberHandler{
		service: service,
		bind:    bind,
	}
}

func (h *MemberHandler) RegisterRoutes(r chi.Router) {
	r.Post("/channels/{id}/members/@me/visibility", httpio.ToHTTPErr(h.hide))
	r.Post("/channels/{id}/members/@me/last-read", httpio.ToHTTPErr(h.updateLastReadMessage))
	r.Post("/channels/{id}/members/@me/pin", httpio.ToHTTPErr(h.updatePinnedAt))
	r.Post("/channels/{id}/members/@me/mute", httpio.ToHTTPErr(h.updateMutedUntil))
}

type IDPath struct {
	ID string `path:"id" validate:"required"`
}

func (h *MemberHandler) hide(w http.ResponseWriter, r *http.Request) error {
	channelID, userID, err := h.memberTarget(r)
	if err != nil {
		return err
	}

	if err := h.service.Hide(r.Context(), channelID, userID); err != nil {
		return err
	}

	httpio.RespondNoContent(w)
	return nil
}

type UpdateLastReadMessageRequest struct {
	LastReadMessageID string `json:"lastReadMessageId" validate:"required"`
}

func (h *MemberHandler) updateLastReadMessage(w http.ResponseWriter, r *http.Request) error {
	channelID, userID, err := h.memberTarget(r)
	if err != nil {
		return err
	}

	var req UpdateLastReadMessageRequest
	if err := h.bind.JSON(w, r, &req); err != nil {
		return err
	}

	lastReadMessageID, err := uuid.Parse(req.LastReadMessageID)
	if err != nil {
		return ErrIDInvalid().Wrap(err)
	}

	member, err := h.service.UpdateLastReadMessage(r.Context(), channelID, userID, lastReadMessageID)
	if err != nil {
		return err
	}

	httpio.RespondOK(w, r, NewMemberDTO(member))
	return nil
}

type UpdatePinnedAtRequest struct {
	IsPinned bool `json:"isPinned"`
}

func (h *MemberHandler) updatePinnedAt(w http.ResponseWriter, r *http.Request) error {
	channelID, userID, err := h.memberTarget(r)
	if err != nil {
		return err
	}

	var req UpdatePinnedAtRequest
	if err := h.bind.JSON(w, r, &req); err != nil {
		return err
	}

	member, err := h.service.UpdatePinnedAt(r.Context(), channelID, userID, req.IsPinned)
	if err != nil {
		return err
	}

	httpio.RespondOK(w, r, NewMemberDTO(member))
	return nil
}

type UpdateMutedUntilRequest struct {
	Duration *string `json:"duration,omitempty"`
}

func (h *MemberHandler) updateMutedUntil(w http.ResponseWriter, r *http.Request) error {
	channelID, userID, err := h.memberTarget(r)
	if err != nil {
		return err
	}

	var req UpdateMutedUntilRequest
	if err := h.bind.JSON(w, r, &req); err != nil {
		return err
	}

	member, err := h.service.UpdateMutedUntil(r.Context(), channelID, userID, req.Duration)
	if err != nil {
		return err
	}

	httpio.RespondOK(w, r, NewMemberDTO(member))
	return nil
}

func (h *MemberHandler) memberTarget(r *http.Request) (channelID, userID uuid.UUID, err error) {
	claims, err := appctx.GetClaims(r.Context())
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}

	var path IDPath
	if err := h.bind.Path(r, &path); err != nil {
		return uuid.Nil, uuid.Nil, err
	}

	channelID, err = uuid.Parse(path.ID)
	if err != nil {
		return uuid.Nil, uuid.Nil, ErrIDInvalid().Wrap(err)
	}
	return channelID, claims.UserID, nil
}
