package user

import (
	"context"
	"time"

	"bonfire-api/internal/db"
	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var ErrEmailLinkInvalid = errs.InvalidArgument("USER_EMAIL_LINK_INVALID", "This link is invalid or has expired.")

var emailUpdateErrors = db.ErrorMapper{
	NotFound: ErrEmailLinkInvalid,
	Constraints: map[string]*errs.Error{
		"users_email_key":                         ErrEmailTaken,
		"user_email_update_requests_user_id_fkey": ErrNotFound,
	},
}

func (r *Repository) EmailUpdateRequestUpsert(ctx context.Context, req *EmailUpdateRequest) error {
	err := r.store.UserEmailUpdateRequestUpsert(ctx, db.UserEmailUpdateRequestUpsertParams{
		UserID:    req.UserID,
		NewEmail:  req.NewEmail,
		TokenHash: req.TokenHash[:],
		ExpiresAt: req.ExpiresAt,
	})
	return emailUpdateErrors.Map(err)
}

func (r *Repository) EmailUpdateRequestConfirm(ctx context.Context, tokenHash [32]byte, now time.Time) (*User, error) {
	row, err := r.store.UserEmailUpdateRequestConfirm(ctx, db.UserEmailUpdateRequestConfirmParams{
		TokenHash: tokenHash[:],
		Now:       now,
	})
	if err != nil {
		return nil, emailUpdateErrors.Map(err)
	}
	return userFromRow(row), nil
}

func (r *Repository) EmailUpdateRequestDelete(ctx context.Context, userID uuid.UUID) error {
	return emailUpdateErrors.Map(r.store.UserEmailUpdateRequestDelete(ctx, userID))
}

func (r *Repository) EmailUpdateRequestDeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	n, err := r.store.UserEmailUpdateRequestDeleteExpired(ctx, now)
	if err != nil {
		return 0, emailUpdateErrors.Map(err)
	}
	return n, nil
}
