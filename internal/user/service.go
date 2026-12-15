package user

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"bonfire-api/internal/appctx"
	"bonfire-api/internal/gateway"
	"bonfire-api/internal/outbox"
	"bonfire-api/internal/pkg/crypto"
	"bonfire-api/internal/pkg/utils"

	"github.com/google/uuid"
)

const (
	emailUpdateWindow      = time.Second
	invalidateCacheTimeout = 2 * time.Second
	broadcastTimeout       = 2 * time.Second
)

type Service struct {
	cache       *Cache
	repo        *Repository
	outboxRepo  OutboxRepository
	tx          Tx
	broadcaster Broadcaster
}

func NewService(
	cache *Cache,
	repo *Repository,
	outboxRepo OutboxRepository,
	tx Tx,
	broadcaster Broadcaster,

) *Service {
	return &Service{
		cache:       cache,
		repo:        repo,
		outboxRepo:  outboxRepo,
		tx:          tx,
		broadcaster: broadcaster,
	}
}

type RequestEmailUpdate struct {
	UserID   uuid.UUID
	Password string
	NewEmail string
}

// RequestEmailUpdate starts an email change for an authenticated user. It
// re-verifies the user's password, then stores a hashed, expiring confirmation
// token and enqueues two emails through the outbox in the same transaction: a
// confirmation link to the new address and a notice to the current one.
//
// If the new address is already registered, it returns nil without sending
// anything, so the response never reveals whether an address is taken.
// ConstantWindow pads every path to the same duration so timing doesn't reveal
// it either. A newer request replaces any pending one, which invalidates the
// older link. Callers must pass NewEmail already trimmed and validated.
func (s *Service) RequestEmailUpdate(ctx context.Context, p RequestEmailUpdate) error {
	defer utils.ConstantWindow(ctx, emailUpdateWindow)()

	u, err := s.fetchAndAuthenticate(ctx, p.UserID, p.Password)
	if err != nil {
		return err
	}

	if strings.EqualFold(u.Email, p.NewEmail) {
		return ErrEmailUnchanged
	}

	exists, err := s.repo.EmailExists(ctx, p.NewEmail)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}

	meta := outbox.NewMetadata(appctx.GetTraceID(ctx), &u.ID)
	token, hash := crypto.NewToken()
	now := time.Now().UTC()
	req := NewEmailUpdateRequest(p.UserID, p.NewEmail, hash, now)

	notice, err := outbox.New(eventEmailUpdateRequestNoticeSent, meta,
		newEventEmailUpdateRequestNoticeSentPayload(u.Email, u.Username, p.NewEmail, now), now)
	if err != nil {
		return err
	}

	confirm, err := outbox.New(eventEmailUpdateRequestConfirmSent, meta,
		newEventEmailUpdateRequestConfirmSentPayload(p.NewEmail, u.Username, token, now), now)
	if err != nil {
		return err
	}

	// Store the request and enqueue both emails atomically: either the link
	// exists and mail will be sent, or neither happens.
	return s.tx.ExecTx(ctx, func(txCtx context.Context) error {
		if err := s.repo.EmailUpdateRequestUpsert(txCtx, req); err != nil {
			return err
		}

		return s.outboxRepo.CreateBatch(txCtx, []*outbox.Event{notice, confirm})
	})
}

// ConfirmEmailUpdate completes an email change from the token in the emailed
// link. A single statement consumes the token, updates the email, marks it
// verified and revokes any pending password-reset request, so the link works
// at most once. It fails with ErrEmailLinkInvalid for an unknown, used or
// expired token (or a disabled/deleted account) and with ErrEmailTaken if
// someone registered the address in the meantime. On success it invalidates
// the user's caches and notifies their connected clients.
func (s *Service) ConfirmEmailUpdate(ctx context.Context, token string) error {
	u, err := s.repo.EmailUpdateRequestConfirm(ctx, crypto.HashToken(token), time.Now().UTC())
	if err != nil {
		return err
	}

	s.invalidateCache(ctx, u.ID)
	s.broadcastToUser(ctx, u.ID, messageEmailUpdated,
		newMessageEmailUpdatedPayload(u.ID, u.Email, u.UpdatedAt))

	return nil
}

type UpdateUsernameParams struct {
	UserID      uuid.UUID
	Password    string
	NewUsername string
}

func (s *Service) UpdateUsername(ctx context.Context, p UpdateUsernameParams) (*User, error) {
	u, err := s.fetchAndAuthenticate(ctx, p.UserID, p.Password)
	if err != nil {
		return nil, err
	}

	if u.Username == p.NewUsername {
		return nil, ErrUsernameUnchanged
	}

	now := time.Now().UTC()

	u, err = s.repo.UpdateUsername(ctx, u.ID, p.NewUsername, now)
	if err != nil {
		return nil, err
	}

	s.invalidateCache(ctx, u.ID)
	// TODO: Get broadcast ids and broadcast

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
	now := time.Now().UTC()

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

	validateNow := time.Now().UTC()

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

	dbNow := time.Now().UTC()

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

	now := time.Now().UTC()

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
	now := time.Now().UTC()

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
	now := time.Now().UTC()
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
	now := time.Now().UTC()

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

func (s *Service) invalidateCache(ctx context.Context, userID uuid.UUID) {
	cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), invalidateCacheTimeout)
	defer cancel()

	if err := s.cache.Remove(cacheCtx, userID); err != nil {
		slog.ErrorContext(cacheCtx, "failed to invalidate user public and private caches",
			slog.String("user_id", userID.String()),
			slog.Any("error", err),
		)
	}
}

func (s *Service) broadcastToUser(ctx context.Context, userID uuid.UUID, msgType string, payload any) {
	bCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), broadcastTimeout)
	defer cancel()

	if err := s.broadcaster.ToUser(bCtx, userID, msgType, payload); err != nil {
		slog.WarnContext(bCtx, "failed to broadcast user message",
			slog.String("type", msgType),
			slog.String("user_id", userID.String()),
			slog.Any("error", err),
		)
	}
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
