package user

import (
	"context"
	"time"

	"bonfire-api/internal/db"
	"bonfire-api/internal/errs"

	"github.com/google/uuid"
)

var (
	fieldViolationReasonAlreadyExists = "ALREADY_EXISTS"
	fieldViolationReasonReserved      = "RESERVED"
)

var (
	ErrNotFound    = errs.NotFound("USER_NOT_FOUND", "User not found.")
	ErrAccountGone = errs.Unauthenticated("ACCOUNT_NOT_FOUND", "Please sign in again.")
	ErrEmailTaken  = errs.AlreadyExists("USER_EMAIL_TAKEN", "This email is already taken.").WithDetails(
		errs.NewBadRequest(errs.NewFieldViolation("email", "This email is already taken.", fieldViolationReasonAlreadyExists)),
	)
	ErrUsernameTaken = errs.AlreadyExists("USER_USERNAME_TAKEN", "This username is already taken.").WithDetails(
		errs.NewBadRequest(errs.NewFieldViolation("username", "This username is already taken.", fieldViolationReasonAlreadyExists)),
	)
	ErrUsernameReserved = errs.InvalidArgument("USER_USERNAME_RESERVED", "This username is reserved.").WithDetails(
		errs.NewBadRequest(errs.NewFieldViolation("username", "This username is reserved.", fieldViolationReasonReserved)),
	)
)

var dbErrors = db.ErrorMapper{
	NotFound: ErrNotFound,
	Constraints: map[string]*errs.Error{
		"users_email_key":               ErrEmailTaken,
		"users_username_key":            ErrUsernameTaken,
		"users_username_reserved_check": ErrUsernameReserved,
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

func (r *Repository) UpdateEmail(ctx context.Context, id uuid.UUID, email string, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserUpdateEmail(ctx, db.UserUpdateEmailParams{
		ID:        id,
		Email:     email,
		UpdatedAt: updatedAt,
	})
	if err != nil {
		return nil, dbErrors.Map(err)
	}

	return userFromRow(row), nil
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

// func (r *Repository) UpdateBatch(ctx context.Context, users []*User) ([]*User, error) {
// 	if len(users) == 0 {
// 		return nil, nil
// 	}

// 	jsonBytes, err := json.Marshal(newUserUpdatePayloads(users))
// 	if err != nil {
// 		return nil, ErrJSONMarshalFailed().Wrap(err)
// 	}

// 	rows, err := r.store.UserUpdateBatch(ctx, jsonBytes)
// 	if err != nil {
// 		return nil, dbErrors.Map(err)
// 	}

// 	return usersFromRows(rows), nil
// }

// func (r *Repository) Update(ctx context.Context, u *User) (*User, error) {
// 	row, err := r.store.UserUpdate(ctx, db.UserUpdateParams{
// 		ID:                     u.ID),
// 		Email:                  u.Email,
// 		Username:               u.Username,
// 		DisplayName:            u.DisplayName,
// 		PasswordHash:           u.PasswordHash,
// 		Bio:                    u.Bio),
// 		BannerColor:            u.BannerColor),
// 		PreferredPresence:      u.PreferredPresence),
// 		PreferredPresenceUntil: u.PreferredPresenceUntil),
// 		VerifiedAt:             u.VerifiedAt,
// 		DisabledAt:             u.DisabledAt,
// 		DeleteScheduledAt:      u.DeleteScheduledAt,
// 		DeletedAt:              u.DeletedAt,
// 		UpdatedAt:              u.UpdatedAt,
// 	})
// 	if err != nil {
// 		return nil, dbErrors.Map(err)
// 	}

// 	return userFromRow(row), nil
// }

// type userUpdatePayload struct {
// 	ID                     uuid.UUID  `json:"id"`
// 	Email                  string     `json:"email"`
// 	Username               string     `json:"username"`
// 	DisplayName            string     `json:"display_name"`
// 	PasswordHash           string     `json:"password_hash"`
// 	Bio                    *string    `json:"bio"`
// 	BannerColor            *string    `json:"banner_color"`
// 	PreferredPresence      *int16     `json:"preferred_presence"`
// 	PreferredPresenceUntil *time.Time `json:"preferred_presence_until"`
// 	VerifiedAt             *time.Time `json:"verified_at"`
// 	DisabledAt             *time.Time `json:"disabled_at"`
// 	DeleteScheduledAt      *time.Time `json:"delete_scheduled_at"`
// 	DeletedAt              *time.Time `json:"deleted_at"`
// 	UpdatedAt              time.Time  `json:"updated_at"`
// }

// func newUserUpdatePayload(u *User) *userUpdatePayload {
// 	if u == nil {
// 		return nil
// 	}

// 	var preferredPresence *int16
// 	if u.PreferredPresence != nil {
// 		v := int16(*u.PreferredPresence)
// 		preferredPresence = &v
// 	}

// 	return &userUpdatePayload{
// 		ID:                     u.ID,
// 		Email:                  u.Email,
// 		Username:               u.Username,
// 		DisplayName:            u.DisplayName,
// 		PasswordHash:           u.PasswordHash,
// 		Bio:                    u.Bio,
// 		BannerColor:            u.BannerColor,
// 		PreferredPresence:      preferredPresence,
// 		PreferredPresenceUntil: u.PreferredPresenceUntil,
// 		VerifiedAt:             u.VerifiedAt,
// 		DisabledAt:             u.DisabledAt,
// 		DeleteScheduledAt:      u.DeleteScheduledAt,
// 		DeletedAt:              u.DeletedAt,
// 		UpdatedAt:              u.UpdatedAt,
// 	}
// }

// func newUserUpdatePayloads(users []*User) []*userUpdatePayload {
// 	payloads := make([]*userUpdatePayload, 0, len(users))
// 	for _, u := range users {
// 		if p := newUserUpdatePayload(u); p != nil {
// 			payloads = append(payloads, p)
// 		}
// 	}
// 	return payloads
// }
