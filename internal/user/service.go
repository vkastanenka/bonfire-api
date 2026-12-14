package user

import (
	"context"
	"strings"
	"time"

	"bonfire-api/internal/errs"
	"bonfire-api/internal/gateway"
	"bonfire-api/internal/pkg/crypto"

	"github.com/google/uuid"
)

var (
	fieldViolationReasonUnchanged = "UNCHANGED"
)

var ErrEmailUnchanged = errs.InvalidArgument("USER_EMAIL_UNCHANGED", "This is already your email.").WithDetails(
	errs.NewBadRequest(errs.NewFieldViolation("email", "This is already your email.", fieldViolationReasonUnchanged)),
)

type Service struct {
	repo *Repository
	tx   Tx
}

func NewService(
	repo *Repository,
	tx Tx,

) *Service {
	return &Service{
		repo: repo,
		tx:   tx,
	}
}

type RequestEmailUpdate struct {
	UserID   uuid.UUID
	Password string
	NewEmail string
}

func (s *Service) RequestEmailUpdate(ctx context.Context, p RequestEmailUpdate) error {
	u, err := s.fetchAndAuthenticate(ctx, p.UserID, p.Password)
	if err != nil {
		return err
	}

	if strings.EqualFold(u.Email, p.NewEmail) {
		return ErrEmailUnchanged
	}

	now := time.Now()
	// token, hash := crypto.NewToken()
	_, hash := crypto.NewToken()
	req := NewEmailUpdateRequest(p.UserID, p.NewEmail, hash, now)

	err = s.tx.ExecTx(ctx, func(txCtx context.Context) error {
		err = s.repo.EmailUpdateRequestUpsert(txCtx, req)
		if err != nil {
			return err
		}

		// TODO: Create outbox event for old email
		// TODO: Create outbox event for new email

		return nil
	})
	if err != nil {
		return err
	}

	return nil
}

func (s *Service) ConfirmEmailUpdate(ctx context.Context, token string) error {
	hash := crypto.HashToken(token)

	_, err := s.repo.EmailUpdateRequestConfirm(ctx, hash, time.Now())
	if err != nil {
		return err
	}

	return nil
}

type UpdateUsernameParams struct {
	UserID      uuid.UUID
	SessionID   uuid.UUID
	Password    string
	NewUsername string
}

func (s *Service) UpdateUsername(ctx context.Context, p UpdateUsernameParams) (*User, error) {
	u, err := s.fetchAndAuthenticate(ctx, p.UserID, p.Password)
	if err != nil {
		return nil, err
	}

	if u.Username == p.NewUsername {
		return u, nil
	}

	now := time.Now()

	u, err = s.repo.UpdateUsername(ctx, u.ID, p.NewUsername, now)
	if err != nil {
		return nil, err
	}

	return u, nil
}

type UpdatePasswordParams struct {
	UserID             uuid.UUID
	SessionID          uuid.UUID
	CurrentPassword    string
	NewPassword        string
	NewPasswordConfirm string
}

func (s *Service) UpdatePassword(ctx context.Context, p UpdatePasswordParams) error {
	if p.CurrentPassword == p.NewPassword {
		return nil
	}

	if p.NewPassword != p.NewPasswordConfirm {
		return ErrPasswordMismatch()
	}

	u, err := s.fetchAndAuthenticate(ctx, p.UserID, p.CurrentPassword)
	if err != nil {
		return err
	}

	newPasswordHash, err := crypto.HashPassword(p.NewPassword)
	if err != nil {
		return err
	}

	var revokedSessionIDs []uuid.UUID
	now := time.Now()

	txErr := s.tx.ExecTx(ctx, func(txCtx context.Context) error {
		u, err = s.repo.UpdatePasswordHash(txCtx, u.ID, newPasswordHash, now)
		if err != nil {
			return err
		}

		revokedSessionIDs, err = s.sessionRepo.RevokeAllExcept(txCtx, u.ID, p.SessionID, now)
		if err != nil {
			return err
		}

		return nil
	})
	if txErr != nil {
		return txErr
	}

	s.cacheDeleteAndRevokeSessions(ctx, p.UserID, revokedSessionIDs, "password update")

	s.broadcastToUserSessions(
		ctx,
		p.UserID,
		revokedSessionIDs,
		MessagePasswordUpdated,
		nil,
		"failed to broadcast password updated",
	)

	return nil
}

type UpdatePreferredPresenceParams struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	Presence  *gateway.Presence
	Duration  *PreferredPresenceDuration
}

func (s *Service) UpdatePreferredPresence(ctx context.Context, p UpdatePreferredPresenceParams) (*User, error) {
	isPreferred := p.Presence == nil || p.Presence.IsPreferred()
	if !isPreferred {
		return nil, ErrPreferredPresenceInvalid()
	}

	validateNow := time.Now()

	var until *time.Time
	if p.Duration != nil {
		var err error
		until, err = p.Duration.CalculateUntil(validateNow)
		if err != nil {
			return nil, err
		}
	}

	u, err := s.Get(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	presenceEqual := (u.PreferredPresence == nil && p.Presence == nil) ||
		(u.PreferredPresence != nil && p.Presence != nil && *u.PreferredPresence == *p.Presence)

	expiresAtEqual := (u.PreferredPresenceUntil == nil && until == nil) ||
		(u.PreferredPresenceUntil != nil && until != nil && u.PreferredPresenceUntil.Equal(*until))

	if presenceEqual && expiresAtEqual {
		return u, nil
	}

	dbNow := time.Now()

	u, err = s.repo.UpdatePreferredPresence(ctx, u.ID, p.Presence, until, dbNow)
	if err != nil {
		return nil, err
	}

	s.cacheDelete(ctx, p.UserID, "preferred presence update")

	s.broadcastToUsers(
		ctx,
		u.ID,
		s.getBroadcastTargetIDs(ctx, p.UserID),
		MessagePreferredPresenceUpdated,
		newPreferredPresenceUpdatedPayload(u.ID, u.EffectivePresence(dbNow), u.PreferredPresenceUntil, u.UpdatedAt),
		"failed to broadcast preferred presence updated",
	)

	return u, nil
}

type UpdateProfileParams struct {
	UserID      uuid.UUID
	SessionID   uuid.UUID
	DisplayName string
	Bio         *string
	BannerColor *string
}

func (s *Service) UpdateProfile(ctx context.Context, p UpdateProfileParams) (*User, error) {
	u, err := s.Get(ctx, p.UserID)
	if err != nil {
		return nil, err
	}

	if u.DisplayName == p.DisplayName &&
		equalStringPtr(u.Bio, p.Bio) &&
		equalStringPtr(u.BannerColor, p.BannerColor) {
		return u, nil
	}

	now := time.Now()

	u, err = s.repo.UpdateProfile(
		ctx,
		p.UserID,
		p.DisplayName,
		p.Bio,
		p.BannerColor,
		now,
	)
	if err != nil {
		return nil, err
	}

	s.cacheDelete(ctx, p.UserID, "profile update")

	s.broadcastToUsers(
		ctx,
		u.ID,
		s.getBroadcastTargetIDs(ctx, p.UserID),
		MessageProfileUpdated,
		newProfileUpdatedPayload(u.ID, u.DisplayName, u.Bio, u.BannerColor, u.UpdatedAt),
		"failed to broadcast profile updated",
	)

	return u, nil
}

type DisableParams struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	Password  string
}

func (s *Service) Disable(ctx context.Context, p DisableParams) error {
	u, err := s.fetchAndAuthenticate(ctx, p.UserID, p.Password)
	if err != nil {
		return err
	}
	if u.IsDisabled() {
		return nil
	}

	var revokedSessionIDs []uuid.UUID
	now := time.Now()

	txErr := s.tx.ExecTx(ctx, func(txCtx context.Context) error {
		u, err = s.repo.SetDisabled(txCtx, p.UserID, &now, now)
		if err != nil {
			return err
		}

		revokedSessionIDs, err = s.sessionRepo.RevokeAll(txCtx, p.UserID, now)
		if err != nil {
			return err
		}

		return nil
	})
	if txErr != nil {
		return txErr
	}

	s.cacheDeleteAndRevokeSessions(ctx, p.UserID, revokedSessionIDs, "account disable")

	s.broadcastToUsers(
		ctx,
		u.ID,
		s.getBroadcastTargetIDs(ctx, p.UserID),
		MessageDisabled,
		newDisabledPayload(u.ID, u.UpdatedAt),
		"failed to broadcast disabled",
	)

	return nil
}

type ScheduleDeleteParams struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
	Password  string
}

func (s *Service) ScheduleDelete(ctx context.Context, p ScheduleDeleteParams) error {
	u, err := s.fetchAndAuthenticate(ctx, p.UserID, p.Password)
	if err != nil {
		return err
	}
	if u.IsScheduledForDeletion() {
		return nil
	}

	var revokedSessionIDs []uuid.UUID
	now := time.Now()
	scheduledAt := now.Add(scheduleDeleteGracePeriod)

	txErr := s.tx.ExecTx(ctx, func(txCtx context.Context) error {
		u, err = s.repo.SetDeleteSchedule(txCtx, p.UserID, &scheduledAt, &now, now)
		if err != nil {
			return err
		}

		revokedSessionIDs, err = s.sessionRepo.RevokeAll(txCtx, p.UserID, now)
		if err != nil {
			return err
		}

		return nil
	})
	if txErr != nil {
		return txErr
	}

	s.cacheDeleteAndRevokeSessions(ctx, p.UserID, revokedSessionIDs, "schedule delete")

	s.broadcastToUsers(
		ctx,
		u.ID,
		s.getBroadcastTargetIDs(ctx, p.UserID),
		MessageDisabled,
		newDisabledPayload(u.ID, u.UpdatedAt),
		"failed to broadcast schedule delete",
	)

	return nil
}

func (s *Service) AnonymizeBatch(ctx context.Context) error {
	now := time.Now()

	users, err := s.repo.ListDeleteScheduled(ctx, now, anonymizeBatchLimit)
	if err != nil {
		return err
	}

	if len(users) == 0 {
		return nil
	}

	for _, u := range users {
		u.Anonymize(now)
	}

	_, err = s.repo.UpdateBatch(ctx, users)
	if err != nil {
		return err
	}

	invalidIDs := make([]uuid.UUID, len(users))
	for i, u := range users {
		invalidIDs[i] = u.ID
	}

	s.cacheDeleteBatch(ctx, invalidIDs, "batch anonymize")

	return nil
}

func (s *Service) fetchAndAuthenticate(ctx context.Context, userID uuid.UUID, password string) (*User, error) {
	c, err := s.repo.GetWithPasswordHash(ctx, userID)
	if err != nil {
		return nil, err
	}

	if err := c.User.EnsureActive(); err != nil {
		return nil, err
	}

	if err := crypto.CompareHashAndPassword(c.PasswordHash, password); err != nil {
		return nil, err
	}

	return c.User, nil
}

func equalStringPtr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}
