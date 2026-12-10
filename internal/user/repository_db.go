package user

import (
	"context"
	"encoding/json"
	"time"

	"bonfire-api/internal/db"
	"bonfire-api/internal/errs"
	"bonfire-api/internal/gateway"

	"github.com/google/uuid"
)

var (
	ErrNotFound    = errs.NotFound("USER_NOT_FOUND", "User not found.")
	ErrAccountGone = errs.Unauthenticated("ACCOUNT_NOT_FOUND", "Please sign in again.")

	ErrEmailTaken = errs.AlreadyExists(
		"USER_EMAIL_TAKEN",
		"This email is already taken.",
		errs.Config{
			Details: []errs.Detail{
				errs.NewBadRequest(
					errs.NewFieldViolation("email", "This email is already taken.", "ALREADY_EXISTS"),
				),
			},
		},
	)

	ErrUsernameTaken = errs.AlreadyExists(
		"USER_USERNAME_TAKEN",
		"This username is already taken.",
		errs.Config{
			Details: []errs.Detail{
				errs.NewBadRequest(
					errs.NewFieldViolation("username", "This username is already taken.", "ALREADY_EXISTS"),
				),
			},
		},
	)

	ErrUsernameReserved = errs.InvalidArgument(
		"USER_USERNAME_RESERVED",
		"This username is reserved.",
		errs.Config{
			Details: []errs.Detail{
				errs.NewBadRequest(
					errs.NewFieldViolation("username", "This username is reserved.", "RESERVED"),
				),
			},
		},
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
		ID:                     db.ToUUID(u.ID),
		Email:                  u.Email,
		Username:               u.Username,
		DisplayName:            u.DisplayName,
		PasswordHash:           u.PasswordHash,
		Bio:                    db.ToTextPtr(u.Bio),
		BannerColor:            db.ToTextPtr(u.BannerColor),
		PreferredPresence:      db.ToInt2Ptr(u.PreferredPresence),
		PreferredPresenceUntil: db.ToTimestamptzPtr(u.PreferredPresenceUntil),
		VerifiedAt:             db.ToTimestamptzPtr(u.VerifiedAt),
		DisabledAt:             db.ToTimestamptzPtr(u.DisabledAt),
		DeleteScheduledAt:      db.ToTimestamptzPtr(u.DeleteScheduledAt),
		DeletedAt:              db.ToTimestamptzPtr(u.DeletedAt),
		UpdatedAt:              db.ToTimestamptz(u.UpdatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) GetAuthByEmail(ctx context.Context, email string) (*User, error) {
	row, err := r.store.UserGetAuthByEmail(ctx, email)
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) GetMe(ctx context.Context, id uuid.UUID) (*Me, error) {
	row, err := r.store.UserGetMe(ctx, db.ToUUID(id))
	if err != nil {
		return nil, dbErrors.Map(err)
	}
	return meFromRow(row), nil
}

func (r *Repository) GetPublic(ctx context.Context, id uuid.UUID) (*Public, error) {
	row, err := r.store.UserGetPublic(ctx, db.ToUUID(id))
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return publicFromRow(row), nil
}

func (r *Repository) GetPublicByUsername(ctx context.Context, username string) (*Public, error) {
	row, err := r.store.UserGetPublicByUsername(ctx, username)
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return publicFromRow(row), nil
}

func (r *Repository) ListPublicByIDs(ctx context.Context, ids []uuid.UUID) ([]*Public, error) {
	rows, err := r.store.UserListPublicByIDs(ctx, db.ToUUIDs(ids))
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return publicsFromRows(rows), nil
}

func (r *Repository) ListDeleteScheduled(ctx context.Context, currentTime time.Time, limitVal int) ([]*User, error) {
	rows, err := r.store.UserListDeleteScheduled(ctx, db.UserListDeleteScheduledParams{
		Now:      db.ToTimestamptz(currentTime),
		LimitVal: int32(limitVal),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return usersFromRows(rows), nil
}

func (r *Repository) Update(ctx context.Context, u *User) (*User, error) {
	row, err := r.store.UserUpdate(ctx, db.UserUpdateParams{
		ID:                     db.ToUUID(u.ID),
		Email:                  u.Email,
		Username:               u.Username,
		DisplayName:            u.DisplayName,
		PasswordHash:           u.PasswordHash,
		Bio:                    db.ToTextPtr(u.Bio),
		BannerColor:            db.ToTextPtr(u.BannerColor),
		PreferredPresence:      db.ToInt2Ptr(u.PreferredPresence),
		PreferredPresenceUntil: db.ToTimestamptzPtr(u.PreferredPresenceUntil),
		VerifiedAt:             db.ToTimestamptzPtr(u.VerifiedAt),
		DisabledAt:             db.ToTimestamptzPtr(u.DisabledAt),
		DeleteScheduledAt:      db.ToTimestamptzPtr(u.DeleteScheduledAt),
		DeletedAt:              db.ToTimestamptzPtr(u.DeletedAt),
		UpdatedAt:              db.ToTimestamptz(u.UpdatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) UpdateEmail(ctx context.Context, id uuid.UUID, email string, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserUpdateEmail(ctx, db.UserUpdateEmailParams{
		ID:        db.ToUUID(id),
		Email:     email,
		UpdatedAt: db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) UpdateUsername(ctx context.Context, id uuid.UUID, username string, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserUpdateUsername(ctx, db.UserUpdateUsernameParams{
		ID:        db.ToUUID(id),
		Username:  username,
		UpdatedAt: db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) UpdatePasswordHash(ctx context.Context, id uuid.UUID, passwordHash string, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserUpdatePasswordHash(ctx, db.UserUpdatePasswordHashParams{
		ID:           db.ToUUID(id),
		PasswordHash: passwordHash,
		UpdatedAt:    db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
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
		ID:          db.ToUUID(id),
		DisplayName: displayName,
		Bio:         db.ToTextPtr(bio),
		BannerColor: db.ToTextPtr(bannerColor),
		UpdatedAt:   db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) UpdatePreferredPresence(
	ctx context.Context,
	id uuid.UUID,
	preferredPresence *gateway.Presence,
	preferredPresenceUntil *time.Time,
	updatedAt time.Time,
) (*User, error) {
	row, err := r.store.UserUpdatePresence(ctx, db.UserUpdatePresenceParams{
		ID:                     db.ToUUID(id),
		PreferredPresence:      db.ToInt2Ptr(preferredPresence),
		PreferredPresenceUntil: db.ToTimestamptzPtr(preferredPresenceUntil),
		UpdatedAt:              db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) Verify(ctx context.Context, id uuid.UUID, verifiedAt *time.Time, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserVerify(ctx, db.UserVerifyParams{
		ID:         db.ToUUID(id),
		VerifiedAt: db.ToTimestamptzPtr(verifiedAt),
		UpdatedAt:  db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) SetDisabled(ctx context.Context, id uuid.UUID, disabledAt *time.Time, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserSetDisabled(ctx, db.UserSetDisabledParams{
		ID:         db.ToUUID(id),
		DisabledAt: db.ToTimestamptzPtr(disabledAt),
		UpdatedAt:  db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) SetDeleteSchedule(ctx context.Context, id uuid.UUID, deleteScheduledAt, disabledAt *time.Time, updatedAt time.Time) (*User, error) {
	row, err := r.store.UserSetDeleteSchedule(ctx, db.UserSetDeleteScheduleParams{
		ID:                db.ToUUID(id),
		DeleteScheduledAt: db.ToTimestamptzPtr(deleteScheduledAt),
		DisabledAt:        db.ToTimestamptzPtr(disabledAt),
		UpdatedAt:         db.ToTimestamptz(updatedAt),
	})
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return userFromRow(row), nil
}

func (r *Repository) UpdateBatch(ctx context.Context, users []*User) ([]*User, error) {
	if len(users) == 0 {
		return nil, nil
	}

	jsonBytes, err := json.Marshal(newUserUpdatePayloads(users))
	if err != nil {
		return nil, ErrJSONMarshalFailed().Wrap(err)
	}

	rows, err := r.store.UserUpdateBatch(ctx, jsonBytes)
	if err != nil {
		return nil, db.NewError(err, db.ResourceUser)
	}

	return usersFromRows(rows), nil
}

func parsePreferredPresence(v int16, valid bool) *gateway.Presence {
	if !valid {
		return nil
	}
	if p, err := gateway.ParsePresenceInt(int(v)); err == nil {
		return &p
	}
	return nil
}

func userFromRow(row db.User) *User {
	return Reconstitute(
		db.FromUUID(row.ID),
		row.Email,
		row.Username,
		row.DisplayName,
		row.PasswordHash,
		db.FromTextPtr(row.Bio),
		db.FromTextPtr(row.BannerColor),
		parsePreferredPresence(row.PreferredPresence.Int16, row.PreferredPresence.Valid),
		db.FromTimestamptzPtr(row.PreferredPresenceUntil),
		db.FromTimestamptzPtr(row.VerifiedAt),
		db.FromTimestamptzPtr(row.DisabledAt),
		db.FromTimestamptzPtr(row.DeleteScheduledAt),
		db.FromTimestamptzPtr(row.DeletedAt),
		db.FromTimestamptz(row.UpdatedAt),
	)
}

func meFromRow(row db.UserGetMeRow) *Me {
	return ReconstituteMe(
		db.FromUUID(row.ID),
		row.Email,
		row.Username,
		row.DisplayName,
		db.FromTextPtr(row.Bio),
		db.FromTextPtr(row.BannerColor),
		parsePreferredPresence(row.PreferredPresence.Int16, row.PreferredPresence.Valid),
		db.FromTimestamptzPtr(row.PreferredPresenceUntil),
		db.FromTimestamptzPtr(row.VerifiedAt),
		db.FromTimestamptzPtr(row.DisabledAt),
		db.FromTimestamptzPtr(row.DeleteScheduledAt),
		db.FromTimestamptzPtr(row.DeletedAt),
		db.FromTimestamptz(row.UpdatedAt),
	)
}

func publicFromRow(row db.UsersPublic) *Public {
	return ReconstitutePublic(
		db.FromUUID(row.ID),
		row.Username,
		row.DisplayName,
		db.FromTextPtr(row.Bio),
		db.FromTextPtr(row.BannerColor),
		db.FromTimestamptzPtr(row.DisabledAt),
		db.FromTimestamptz(row.UpdatedAt),
	)
}

func usersFromRows(rows []db.User) []*User {
	users := make([]*User, len(rows))
	for i, row := range rows {
		users[i] = userFromRow(row)
	}
	return users
}

func publicsFromRows(rows []db.UsersPublic) []*Public {
	users := make([]*Public, len(rows))
	for i, row := range rows {
		users[i] = publicFromRow(row)
	}
	return users
}

type userUpdatePayload struct {
	ID                     uuid.UUID  `json:"id"`
	Email                  string     `json:"email"`
	Username               string     `json:"username"`
	DisplayName            string     `json:"display_name"`
	PasswordHash           string     `json:"password_hash"`
	Bio                    *string    `json:"bio"`
	BannerColor            *string    `json:"banner_color"`
	PreferredPresence      *int16     `json:"preferred_presence"`
	PreferredPresenceUntil *time.Time `json:"preferred_presence_until"`
	VerifiedAt             *time.Time `json:"verified_at"`
	DisabledAt             *time.Time `json:"disabled_at"`
	DeleteScheduledAt      *time.Time `json:"delete_scheduled_at"`
	DeletedAt              *time.Time `json:"deleted_at"`
	UpdatedAt              time.Time  `json:"updated_at"`
}

func newUserUpdatePayload(u *User) *userUpdatePayload {
	if u == nil {
		return nil
	}

	var preferredPresence *int16
	if u.PreferredPresence != nil {
		v := int16(*u.PreferredPresence)
		preferredPresence = &v
	}

	return &userUpdatePayload{
		ID:                     u.ID,
		Email:                  u.Email,
		Username:               u.Username,
		DisplayName:            u.DisplayName,
		PasswordHash:           u.PasswordHash,
		Bio:                    u.Bio,
		BannerColor:            u.BannerColor,
		PreferredPresence:      preferredPresence,
		PreferredPresenceUntil: u.PreferredPresenceUntil,
		VerifiedAt:             u.VerifiedAt,
		DisabledAt:             u.DisabledAt,
		DeleteScheduledAt:      u.DeleteScheduledAt,
		DeletedAt:              u.DeletedAt,
		UpdatedAt:              u.UpdatedAt,
	}
}

func newUserUpdatePayloads(users []*User) []*userUpdatePayload {
	payloads := make([]*userUpdatePayload, 0, len(users))
	for _, u := range users {
		if p := newUserUpdatePayload(u); p != nil {
			payloads = append(payloads, p)
		}
	}
	return payloads
}
