package auth

import (
	"bonfire-api/internal/appctx"
	"bonfire-api/internal/crypto"
	"context"
	"crypto/subtle"
	"log/slog"
	"time"

	"github.com/google/uuid"
)

type RefreshParams struct {
	RefreshToken string
	ClientMeta   appctx.ClientMeta
}

type RefreshResult struct {
	AccessToken           string
	RefreshToken          string
	RefreshTokenExpiresAt time.Time
}

func (s *Service) Refresh(ctx context.Context, p RefreshParams) (RefreshResult, error) {
	claims, err := s.tokenProvider.VerifyRefresh(p.RefreshToken)
	if err != nil {
		return RefreshResult{}, err
	}

	if err = s.tokenCache.ConsumeRefresh(ctx, claims); err != nil {
		return RefreshResult{}, err
	}

	sess, err := s.sessionRepo.Get(ctx, claims.SessionID)
	if err != nil {
		return RefreshResult{}, err
	}

	if sess.IsRevoked() {
		return RefreshResult{}, ErrSessionRevoked()
	}

	now := time.Now()

	if sess.IsExpired(now) {
		return RefreshResult{}, ErrSessionExpired()
	}

	candidateBytes := crypto.HashToken(p.RefreshToken)
	var revokedIDs []uuid.UUID

	if subtle.ConstantTimeCompare(candidateBytes[:], sess.RefreshTokenHash[:]) != 1 {
		revokedIDs, err = s.sessionRepo.RevokeAll(ctx, sess.UserID, now)
		if err != nil {
			return RefreshResult{}, err
		}

		if len(revokedIDs) > 0 {
			s.cacheDeleteSessionBatch(ctx, claims.UserID, revokedIDs, "refresh failure")
			s.broadcastAllSessionsRevoked(ctx, claims.UserID)
		}

		return RefreshResult{}, ErrTokenInvalid()
	}

	tokenPair, err := s.tokenProvider.GeneratePair(sess.UserID, sess.ID)
	if err != nil {
		return RefreshResult{}, err
	}

	sess, err = s.sessionRepo.RotateRefreshTokenHash(
		ctx,
		sess.ID,
		sess.RefreshTokenHash,
		crypto.HashToken(tokenPair.Refresh),
		p.ClientMeta.IP,
		p.ClientMeta.UserAgent,
		p.ClientMeta.OS,
		p.ClientMeta.Client,
		tokenPair.RefreshExpiresAt,
		now,
	)
	if err != nil {
		return RefreshResult{}, err
	}

	cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()

	if err := s.sessionCache.Set(cacheCtx, sess); err != nil {
		slog.WarnContext(cacheCtx, "failed to update session cache after token refresh",
			slog.String("user_id", sess.UserID.String()),
			slog.String("session_id", sess.ID.String()),
			slog.Any("error", err),
		)
	}

	return RefreshResult{
		AccessToken:           tokenPair.Access,
		RefreshToken:          tokenPair.Refresh,
		RefreshTokenExpiresAt: tokenPair.RefreshExpiresAt,
	}, nil
}
