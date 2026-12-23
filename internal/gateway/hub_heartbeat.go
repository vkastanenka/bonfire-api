package gateway

import (
	"context"
	"log/slog"
	"time"
)

const (
	// A quarter of the TTL tolerates consecutive failed renewals.
	heartbeatPollInterval = connKeyTTL / 4
	heartbeatTickTimeout  = 3 * time.Second
)

func (h *Hub) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(heartbeatPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.heartbeat(ctx)
		}
	}
}

// heartbeat renews every registered client and closes the stale ones.
func (h *Hub) heartbeat(ctx context.Context) {
	h.mu.RLock()
	clients := make([]*client, 0, len(h.clients))
	entries := make([]heartbeatEntry, 0, len(h.clients))
	for _, c := range h.clients {
		if !c.registered.Load() {
			continue
		}
		clients = append(clients, c)
		entries = append(entries, heartbeatEntry{userID: c.userID, sessionID: c.sessionID})
	}
	h.mu.RUnlock()

	if len(entries) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), heartbeatTickTimeout)
	defer cancel()

	var failed, lost, replaced int
	var firstErr error
	for i, o := range h.sessions.heartbeat(ctx, h.id, entries) {
		switch {
		case o.err != nil:
			failed++
			if firstErr == nil {
				firstErr = o.err
			}
		case o.status == heartbeatLost:
			lost++
			go clients[i].closeWith(closeCodeResync, "resync")
		case o.status == heartbeatReplaced:
			replaced++
			go clients[i].closeWith(closeCodeSessionReplaced, "session replaced")
		}
	}

	if failed > 0 {
		slog.WarnContext(ctx, "heartbeat tick had failures",
			"hub_id", h.id, "clients", len(entries), "failed", failed, "first_error", firstErr)
	}
	if lost > 0 || replaced > 0 {
		slog.InfoContext(ctx, "heartbeat closed stale connections",
			"hub_id", h.id, "lost", lost, "replaced", replaced)
	}
}
