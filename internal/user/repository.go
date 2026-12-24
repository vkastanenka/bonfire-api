package user

import (
	"context"
	"time"

	"bonfire-api/internal/db"
	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var dbErrors = db.ErrorMapper{
	NotFound: ErrNotFound,
	Constraints: map[string]*errs.Error{
		"users_email_key":               ErrEmailTaken,
		"users_username_key":            ErrUsernameTaken,
		"users_username_reserved_check": ErrUsernameReserved,
	},
}

var dbPasswordErrors = db.ErrorMapper{
	NotFound: ErrPasswordNotFound,
	Constraints: map[string]*errs.Error{
		"user_passwords_pkey":         ErrPasswordExists,
		"user_passwords_user_id_fkey": ErrNotFound,
	},
}

var dbPasswordResetErrors = db.ErrorMapper{
	NotFound: ErrPasswordResetLinkInvalid,
	Constraints: map[string]*errs.Error{
		"user_password_reset_requests_user_id_fkey": ErrNotFound,
	},
}

var dbEmailUpdateErrors = db.ErrorMapper{
	NotFound: ErrEmailLinkInvalid,
	Constraints: map[string]*errs.Error{
		"users_email_key":                         ErrEmailTaken,
		"user_email_update_requests_user_id_fkey": ErrNotFound,
	},
}

type Repository struct {
	store *db.Store
}

func NewRepository(store *db.Store) *Repository {
	return &Repository{store: store}
}

func (r *Repository) Create(ctx context.Context, u *User) (*User, error) {
	row, err := r.store.UserCreate(ctx, db.UserCreateParams{
		ID:                     u.ID,
		UpdatedAt:              u.UpdatedAt,
		EmailVerifiedAt:        u.EmailVerifiedAt,
		DisabledAt:             u.DisabledAt,
		DeleteScheduledAt:      u.DeleteScheduledAt,
		DeletedAt:              u.DeletedAt,
		PreferredPresenceUntil: u.PreferredPresenceUntil,
		PreferredPresence:      db.ToInt16Ptr(u.PreferredPresence),
		Email:                  u.Email,
		Username:               u.Username,
		DisplayName:            u.DisplayName,
		Bio:                    u.Bio,
		BannerColor:            u.BannerColor,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
}

func (r *Repository) Get(ctx context.Context, id uuid.UUID) (*User, error) {
	row, err := r.store.UserGet(ctx, id)
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
}

func (r *Repository) GetPublic(ctx context.Context, id uuid.UUID) (*Public, error) {
	row, err := r.store.UserGetPublic(ctx, id)
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return publicFromRow(row), nil
}

func (r *Repository) GetPublicByUsername(ctx context.Context, username string) (*Public, error) {
	row, err := r.store.UserGetPublicByUsername(ctx, username)
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return publicFromRow(row), nil
}

func (r *Repository) ListPublicByIDs(ctx context.Context, ids []uuid.UUID) ([]*Public, error) {
	rows, err := r.store.UserListPublicByIDs(ctx, ids)
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return publicsFromRows(rows), nil
}

func (r *Repository) ListDeleteScheduled(ctx context.Context, currentTime time.Time, limitVal int) ([]*User, error) {
	rows, err := r.store.UserListDeleteScheduled(ctx, db.UserListDeleteScheduledParams{
		Now:      currentTime,
		LimitVal: int32(limitVal),
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return usersFromRows(rows), nil
}

func (r *Repository) UpdateUsername(ctx context.Context, id uuid.UUID, username string, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserUpdateUsername(ctx, db.UserUpdateUsernameParams{
		ID:        id,
		Username:  username,
		UpdatedAt: updatedAt,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
}

func (r *Repository) UpdateProfile(
	ctx context.Context,
	id uuid.UUID,
	displayName string,
	bio *string,
	bannerColor *string,
	updatedAt time.Time,
) (*User, error) {
	row, err := r.store.UserUpdateProfile(ctx, db.UserUpdateProfileParams{
		ID:          id,
		DisplayName: displayName,
		Bio:         bio,
		BannerColor: bannerColor,
		UpdatedAt:   updatedAt,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
}

func (r *Repository) UpdatePreferredPresence(
	ctx context.Context,
	id uuid.UUID,
	preferredPresence *PreferredPresence,
	preferredPresenceUntil *time.Time,
	updatedAt time.Time,
) (*User, error) {
	row, err := r.store.UserUpdatePreferredPresence(ctx, db.UserUpdatePreferredPresenceParams{
		ID:                     id,
		PreferredPresence:      db.ToInt16Ptr(preferredPresence),
		PreferredPresenceUntil: preferredPresenceUntil,
		UpdatedAt:              updatedAt,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
}

func (r *Repository) VerifyEmail(ctx context.Context, id uuid.UUID, emailVerifiedAt time.Time, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserVerifyEmail(ctx, db.UserVerifyEmailParams{
		ID:              id,
		EmailVerifiedAt: emailVerifiedAt,
		UpdatedAt:       updatedAt,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
}

func (r *Repository) SetDisabled(ctx context.Context, id uuid.UUID, disabledAt *time.Time, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserSetDisabled(ctx, db.UserSetDisabledParams{
		ID:         id,
		DisabledAt: disabledAt,
		UpdatedAt:  updatedAt,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
}

func (r *Repository) SetDeleteSchedule(ctx context.Context, id uuid.UUID, deleteScheduledAt, disabledAt *time.Time, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserSetDeleteSchedule(ctx, db.UserSetDeleteScheduleParams{
		ID:                id,
		DeleteScheduledAt: deleteScheduledAt,
		DisabledAt:        disabledAt,
		UpdatedAt:         updatedAt,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
}

func (r *Repository) EmailExists(ctx context.Context, email string) (bool, error) {
	exists, err := r.store.UserEmailExists(ctx, email)
	if err != nil {
		return false, dbErrors.Map(err)
	}

	return exists, nil
}

func userFromRow(row db.User) *User {
	return &User{
		ID:                     row.ID,
		Email:                  row.Email,
		Username:               row.Username,
		DisplayName:            row.DisplayName,
		Bio:                    row.Bio,
		BannerColor:            row.BannerColor,
		PreferredPresence:      db.FromInt16Ptr[PreferredPresence](row.PreferredPresence),
		PreferredPresenceUntil: row.PreferredPresenceUntil,
		EmailVerifiedAt:        row.EmailVerifiedAt,
		DisabledAt:             row.DisabledAt,
		DeleteScheduledAt:      row.DeleteScheduledAt,
		DeletedAt:              row.DeletedAt,
		UpdatedAt:              row.UpdatedAt,
	}
}

func usersFromRows(rows []db.User) []*User {
	users := make([]*User, len(rows))
	for i, row := range rows {
		users[i] = userFromRow(row)
	}
	return users
}

func publicFromRow(row db.UserPublic) *Public {
	return &Public{
		ID:          row.ID,
		Username:    row.Username,
		DisplayName: row.DisplayName,
		Bio:         row.Bio,
		BannerColor: row.BannerColor,
		DisabledAt:  row.DisabledAt,
		UpdatedAt:   row.UpdatedAt,
	}
}

func publicsFromRows(rows []db.UserPublic) []*Public {
	users := make([]*Public, len(rows))
	for i, row := range rows {
		users[i] = publicFromRow(row)
	}
	return users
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
	return dbPasswordErrors.Map(err)
}

func (r *Repository) GetPassword(ctx context.Context, id uuid.UUID) (*Password, error) {
	row, err := r.store.UserPasswordGet(ctx, id)
	if err != nil {
		return nil, dbPasswordErrors.Map(err)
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
		return dbPasswordErrors.Map(err)
	}
	if n == 0 {
		return ErrPasswordNotFound
	}
	return nil
}

func (r *Repository) DeletePassword(ctx context.Context, id uuid.UUID) error {
	n, err := r.store.UserPasswordDelete(ctx, id)
	if err != nil {
		return dbPasswordErrors.Map(err)
	}
	if n == 0 {
		return ErrPasswordNotFound
	}
	return nil
}

func (r *Repository) PasswordResetRequestUpsert(ctx context.Context, req *PasswordResetRequest) error {
	err := r.store.UserPasswordResetRequestUpsert(ctx, db.UserPasswordResetRequestUpsertParams{
		UserID:    req.UserID,
		TokenHash: req.TokenHash[:],
		ExpiresAt: req.ExpiresAt,
	})
	return dbPasswordResetErrors.Map(err)
}

func (r *Repository) PasswordResetRequestConsume(
	ctx context.Context, tokenHash [32]byte, passwordHash string, now time.Time,
) (uuid.UUID, error) {
	id, err := r.store.UserPasswordResetRequestConsume(ctx, db.UserPasswordResetRequestConsumeParams{
		TokenHash:    tokenHash[:],
		PasswordHash: passwordHash,
		Now:          now,
	})
	if err != nil {
		return uuid.Nil, dbPasswordResetErrors.Map(err)
	}
	return id, nil
}

func (r *Repository) PasswordResetRequestDeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	n, err := r.store.UserPasswordResetRequestDeleteExpired(ctx, now)
	if err != nil {
		return 0, dbPasswordResetErrors.Map(err)
	}
	return n, nil
}

func (r *Repository) EmailUpdateRequestUpsert(ctx context.Context, req *EmailUpdateRequest) error {
	err := r.store.UserEmailUpdateRequestUpsert(ctx, db.UserEmailUpdateRequestUpsertParams{
		UserID:    req.UserID,
		NewEmail:  req.NewEmail,
		TokenHash: req.TokenHash[:],
		ExpiresAt: req.ExpiresAt,
	})
	return dbEmailUpdateErrors.Map(err)
}

func (r *Repository) EmailUpdateRequestConfirm(ctx context.Context, tokenHash [32]byte, now time.Time) (*User, error) {
	row, err := r.store.UserEmailUpdateRequestConfirm(ctx, db.UserEmailUpdateRequestConfirmParams{
		TokenHash: tokenHash[:],
		Now:       now,
	})
	if err != nil {
		return nil, dbEmailUpdateErrors.Map(err)
	}
	return userFromRow(row), nil
}

func (r *Repository) EmailUpdateRequestDeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	n, err := r.store.UserEmailUpdateRequestDeleteExpired(ctx, now)
	if err != nil {
		return 0, dbEmailUpdateErrors.Map(err)
	}
	return n, nil
}

// Change password: UpdatePassword plus the revoke, in one ExecTx.
// Disable and delete schedule: SetDisabled (when disabling) and SetDeleteSchedule.
// Final soft-delete: in your delete job.
func (r *Repository) RevokePendingRequests(ctx context.Context, userID uuid.UUID) error {
	return dbErrors.Map(r.store.UserPendingRequestsRevoke(ctx, userID))
}
