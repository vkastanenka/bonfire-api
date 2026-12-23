package gateway

import (
	"bonfire-api/internal/util"
	"context"
	"time"
)

const (
	heartbeatInterval = connKeyTTL / 4
	heartbeatTimeout  = 2 * time.Second
)

func (h *Hub) heartbeatWorker(ctx context.Context) {
	ticker := time.NewTicker(heartbeatInterval)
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

func (h *Hub) heartbeat(ctx context.Context) {
	h.mu.RLock()
	clients := make([]*client, 0, len(h.clients))
	entries := make([]clientRef, 0, len(h.clients))
	for _, c := range h.clients {
		if !c.registered.Load() {
			continue
		}
		clients = append(clients, c)
		entries = append(entries, clientRef{userID: c.userID, sessionID: c.sessionID})
	}
	h.mu.RUnlock()

	if len(entries) == 0 {
		return
	}

	var failed int
	var lastErr error
	for i, o := range h.sessions.heartbeat(ctx, h.id, entries) {
		switch {
		case o.err != nil:
			failed, lastErr = failed+1, o.err
		case o.status == heartbeatLost:
			c := clients[i]
			time.AfterFunc(util.Jitter(resyncSpread, resyncSpread), func() {
				c.closeWith(closeCodeResync, "resync")
			})
		case o.status == heartbeatReplaced:
			go clients[i].closeWith(closeCodeSessionReplaced, "session replaced")
		}
	}

	if failed > 0 && ctx.Err() == nil {
		h.log.WarnContext(ctx, "heartbeat renewals failed",
			"failed", failed, "error", lastErr)
	}
}
