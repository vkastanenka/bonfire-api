package gateway

import (
	"bonfire-api/internal/errs"
	"bonfire-api/internal/redisx"
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	uuidSize          = len(uuid.UUID{})
	ticketPayloadSize = uuidSize * 2
	ticketTTL         = 30 * time.Second
)

var (
	errTicketRejected = errs.Unauthenticated("GATEWAY_TICKET_REJECTED", "Ticket is invalid or expired.")
)

func ticketKey(id uuid.UUID) string {
	return "gateway:ticket:" + id.String() + ":v1"
}

// TicketStore issues and redeems single-use WebSocket upgrade tickets.
type TicketStore struct {
	client redis.Cmdable
}

func NewTicketStore(client redis.Cmdable) *TicketStore {
	return &TicketStore{client: client}
}

func (s *TicketStore) printTicket(ctx context.Context, userID, sessionID uuid.UUID) (uuid.UUID, error) {
	id := uuid.New()

	var payload [ticketPayloadSize]byte
	copy(payload[:uuidSize], userID[:])
	copy(payload[uuidSize:], sessionID[:])

	if err := s.client.Set(ctx, ticketKey(id), payload[:], ticketTTL).Err(); err != nil {
		return uuid.Nil, redisx.MapError(err)
	}
	return id, nil
}

func (s *TicketStore) punchTicket(ctx context.Context, id uuid.UUID) (userID, sessionID uuid.UUID, err error) {
	val, err := s.client.GetDel(ctx, ticketKey(id)).Bytes()
	if redisx.IsMiss(err) {
		return uuid.Nil, uuid.Nil, errTicketRejected
	}
	if err != nil {
		return uuid.Nil, uuid.Nil, redisx.MapError(err)
	}
	if len(val) != ticketPayloadSize {
		return uuid.Nil, uuid.Nil, redisx.ErrCorrupted.WithCause(
			fmt.Errorf("ticket payload is %d bytes, want %d", len(val), ticketPayloadSize))
	}

	copy(userID[:], val[:uuidSize])
	copy(sessionID[:], val[uuidSize:])
	return userID, sessionID, nil
}
