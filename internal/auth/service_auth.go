package auth

import (
	"bonfire-api/internal/appctx"
	"bonfire-api/internal/errs"
	"bonfire-api/internal/outbox"
	"bonfire-api/internal/pkg/crypto"
	"bonfire-api/internal/user"
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

type LoginParams struct {
	Email      string
	Password   string
	ClientMeta appctx.ClientMeta
}

type LoginResult struct {
	AccessToken           string
	RefreshToken          string
	RefreshTokenExpiresAt time.Time
}

func (s *Service) Login(ctx context.Context, p LoginParams) (LoginResult, error) {
	blocked, ttl, err := s.shieldCache.GetCooldown(ctx, "auth", "login", p.Email)
	if err != nil {
		slog.WarnContext(ctx, "failed to get login cooldown cache", slog.Any("error", err))
	} else if blocked {
		return LoginResult{}, ErrCooldownExceeded().Retry(ttl)
	}

	u, err := s.userRepo.GetByEmail(ctx, p.Email)
	if err != nil {
		// TODO: adopt this pattern: errors.Is(err, user.ErrNotFound)
		if errs.IsNotFound(err) {
			crypto.CompareDummyHashAndPassword(p.Password)
			return LoginResult{}, ErrCredentialsInvalid().Wrap(err)
		}
		return LoginResult{}, err
	}

	err = crypto.CompareHashAndPassword(u.PasswordHash, p.Password)
	if err != nil {
		if _, shieldErr := s.shieldCache.RecordFailure(ctx, "auth", "login", p.Email); shieldErr != nil {
			slog.WarnContext(ctx, "failed to record login failure", slog.Any("error", shieldErr))
		}
		return LoginResult{}, ErrCredentialsInvalid().Wrap(err)
	}

	now := time.Now()

	sess, tokenPair, err := s.generateSession(u.ID, p.ClientMeta, now)
	if err != nil {
		return LoginResult{}, err
	}

	if u.IsDisabled() || u.IsScheduledForDeletion() {
		txErr := s.tx.ExecTx(ctx, func(txCtx context.Context) error {
			if u.IsScheduledForDeletion() {
				u, err = s.userRepo.SetDeleteSchedule(txCtx, u.ID, nil, nil, now)
			} else {
				u, err = s.userRepo.SetDisabled(txCtx, u.ID, nil, now)
			}
			if err != nil {
				return err
			}

			sess, err = s.sessionRepo.Create(txCtx, sess)
			return err
		})
		if txErr != nil {
			return LoginResult{}, txErr
		}
	} else {
		sess, err = s.sessionRepo.Create(ctx, sess)
		if err != nil {
			return LoginResult{}, err
		}
	}

	s.cacheLogin(ctx, u, sess, "login")

	return LoginResult{
		AccessToken:           tokenPair.Access,
		RefreshToken:          tokenPair.Refresh,
		RefreshTokenExpiresAt: tokenPair.RefreshExpiresAt,
	}, nil
}

type RegisterParams struct {
	Email       string
	Username    string
	DisplayName *string
	Password    string
	ClientMeta  appctx.ClientMeta
}

func (p RegisterParams) ResolveDisplayName() string {
	if p.DisplayName != nil && *p.DisplayName != "" {
		return *p.DisplayName
	}
	return p.Username
}

type RegisterResult struct {
	AccessToken           string
	RefreshToken          string
	RefreshTokenExpiresAt time.Time
}

func (s *Service) Register(ctx context.Context, p RegisterParams) (RegisterResult, error) {
	uID, err := uuid.NewV7()
	if err != nil {
		return RegisterResult{}, ErrIDGenerateFailed().
			Resource("domain", "user", "", "").
			Wrap(err)
	}

	pHash, err := crypto.HashPassword(p.Password)
	if err != nil {
		return RegisterResult{}, err
	}

	now := time.Now()

	u := user.New(
		uID,
		p.Email,
		p.Username,
		p.ResolveDisplayName(),
		pHash,
		now,
	)

	sess, tokenPair, err := s.generateSession(u.ID, p.ClientMeta, now)
	if err != nil {
		return RegisterResult{}, err
	}

	evToken, _, err := s.tokenProvider.GenerateEmailVerify(u.ID)
	if err != nil {
		return RegisterResult{}, err
	}

	txErr := s.tx.ExecTx(ctx, func(txCtx context.Context) error {
		if u, err = s.userRepo.Create(txCtx, u); err != nil {
			return err
		}

		sess, err = s.sessionRepo.Create(txCtx, sess)
		if err != nil {
			return err
		}

		event, err := outbox.New(
			EventRegistered,
			outbox.NewMetadata(appctx.GetTraceID(txCtx), &u.ID, &sess.ID, nil),
			newEventRegisteredPayload(u.Email, u.Username, evToken, now),
			now,
		)
		if err != nil {
			return err
		}

		return s.outboxRepo.Create(txCtx, event)
	})
	if txErr != nil {
		return RegisterResult{}, txErr
	}

	s.cacheLogin(ctx, u, sess, "registration")

	return RegisterResult{
		AccessToken:           tokenPair.Access,
		RefreshToken:          tokenPair.Refresh,
		RefreshTokenExpiresAt: tokenPair.RefreshExpiresAt,
	}, nil
}
