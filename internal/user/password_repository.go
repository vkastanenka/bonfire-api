package user

import (
	"context"

	"bonfire-api/internal/db"
	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var (
	ErrPasswordNotFound = errs.NotFound("USER_PASSWORD_NOT_FOUND", "Password not found.")
	ErrPasswordExists   = errs.AlreadyExists("USER_PASSWORD_EXISTS", "A password is already set.")
)

var passwordErrors = db.ErrorMapper{
	NotFound: ErrPasswordNotFound,
	Constraints: map[string]*errs.Error{
		"user_passwords_pkey":         ErrPasswordExists,
		"user_passwords_user_id_fkey": ErrNotFound,
	},
}

func (r *Repository) GetWithPasswordHash(ctx context.Context, id uuid.UUID) (*WithPasswordHash, error) {
	row, err := r.store.UserGetWithPasswordHash(ctx, id)
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return &WithPasswordHash{
		User:         userFromRow(row.User),
		PasswordHash: row.PasswordHash,
	}, nil
}

func (r *Repository) GetWithPasswordHashByEmail(ctx context.Context, email string) (*WithPasswordHash, error) {
	row, err := r.store.UserGetWithPasswordHashByEmail(ctx, email)
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return &WithPasswordHash{
		User:         userFromRow(row.User),
		PasswordHash: row.PasswordHash,
	}, nil
}

func (r *Repository) CreatePassword(ctx context.Context, p *Password) error {
	err := r.store.UserPasswordCreate(ctx, db.UserPasswordCreateParams{
		UserID:       p.UserID,
		PasswordHash: p.PasswordHash,
		UpdatedAt:    p.UpdatedAt,
	})
	return passwordErrors.Map(err)
}

func (r *Repository) GetPassword(ctx context.Context, id uuid.UUID) (*Password, error) {
	row, err := r.store.UserPasswordGet(ctx, id)
	if err != nil {
		return nil, passwordErrors.Map(err)
	}

	return &Password{
		UserID:       row.UserID,
		PasswordHash: row.PasswordHash,
		UpdatedAt:    row.UpdatedAt,
	}, nil
}

func (r *Repository) UpdatePassword(ctx context.Context, p *Password) error {
	n, err := r.store.UserPasswordUpdate(ctx, db.UserPasswordUpdateParams{
		UserID:       p.UserID,
		PasswordHash: p.PasswordHash,
		UpdatedAt:    p.UpdatedAt,
	})
	if err != nil {
		return passwordErrors.Map(err)
	}
	if n == 0 {
		return ErrPasswordNotFound
	}
	return nil
}

func (r *Repository) DeletePassword(ctx context.Context, id uuid.UUID) error {
	n, err := r.store.UserPasswordDelete(ctx, id)
	if err != nil {
		return passwordErrors.Map(err)
	}
	if n == 0 {
		return ErrPasswordNotFound
	}
	return nil
}
