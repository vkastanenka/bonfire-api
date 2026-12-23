package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"
)

// Broadcaster delivers events to users' sessions through the hubs that own them.
type Broadcaster struct {
	store  *SessionStore
	pubsub pubSub
}

func NewBroadcaster(store *SessionStore, pubsub pubSub) *Broadcaster {
	return &Broadcaster{store: store, pubsub: pubsub}
}

// ToUser sends an event to all of a user's sessions except those excluded.
func (b *Broadcaster) ToUser(ctx context.Context, userID uuid.UUID, messageType string, payload any, exclude ...uuid.UUID) error {
	return b.ToUsers(ctx, []uuid.UUID{userID}, messageType, payload, exclude...)
}

// ToUsers sends an event to every session of the users except those excluded.
func (b *Broadcaster) ToUsers(ctx context.Context, userIDs []uuid.UUID, messageType string, payload any, exclude ...uuid.UUID) error {
	return b.publish(ctx, userIDs, messageType, payload, func(sessionID uuid.UUID) bool {
		return !slices.Contains(exclude, sessionID)
	})
}

// ToUserSession sends an event to one of a user's sessions.
func (b *Broadcaster) ToUserSession(ctx context.Context, userID, sessionID uuid.UUID, messageType string, payload any) error {
	return b.ToUserSessions(ctx, userID, []uuid.UUID{sessionID}, messageType, payload)
}

// ToUserSessions sends an event to specific sessions of a user.
func (b *Broadcaster) ToUserSessions(ctx context.Context, userID uuid.UUID, sessionIDs []uuid.UUID, messageType string, payload any) error {
	if len(sessionIDs) == 0 {
		return nil
	}
	return b.publish(ctx, []uuid.UUID{userID}, messageType, payload, func(sessionID uuid.UUID) bool {
		return slices.Contains(sessionIDs, sessionID)
	})
}

// CloseSession tells a hub to close one session.
func (b *Broadcaster) CloseSession(ctx context.Context, hubID, sessionID uuid.UUID, code int, reason string) error {
	return b.publishToHubs(ctx, map[uuid.UUID]hubEvent{
		hubID: {
			SessionIDs: []uuid.UUID{sessionID},
			Close:      &closeDirective{Code: code, Reason: reason},
		},
	})
}

// publish groups the kept sessions by hub and sends each hub one event.
func (b *Broadcaster) publish(
	ctx context.Context,
	userIDs []uuid.UUID,
	messageType string,
	payload any,
	keep func(sessionID uuid.UUID) bool,
) error {
	if len(userIDs) == 0 {
		return nil
	}

	routes, err := b.store.getSessionRoutes(ctx, userIDs)
	if err != nil {
		return err
	}

	hubSessions := make(map[uuid.UUID][]uuid.UUID)
	for _, sessions := range routes {
		for sessionID, hubID := range sessions {
			if keep(sessionID) {
				hubSessions[hubID] = append(hubSessions[hubID], sessionID)
			}
		}
	}
	if len(hubSessions) == 0 {
		return nil
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("gateway: marshal %s payload: %w", messageType, err)
	}
	message, err := json.Marshal(Message{Type: messageType, Data: data})
	if err != nil {
		return fmt.Errorf("gateway: marshal %s message: %w", messageType, err)
	}

	events := make(map[uuid.UUID]hubEvent, len(hubSessions))
	for hubID, sessionIDs := range hubSessions {
		events[hubID] = hubEvent{SessionIDs: sessionIDs, Message: message}
	}
	return b.publishToHubs(ctx, events)
}

func (b *Broadcaster) publishToHubs(ctx context.Context, events map[uuid.UUID]hubEvent) error {
	messages := make(map[string][]byte, len(events))
	for hubID, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			return fmt.Errorf("gateway: marshal hub event: %w", err)
		}
		messages[hubEventsChannel(hubID)] = data
	}
	return b.pubsub.Publish(ctx, messages)
}
