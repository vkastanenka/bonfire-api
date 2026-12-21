package gateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"bonfire-api/internal/redisx"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	// uuidSize is the byte length of a serialized UUID.
	uuidSize = 16
	// ticketPayloadSize is the binary layout of a stored ticket: 16-byte userID
	// followed by 16-byte sessionID.
	ticketPayloadSize = uuidSize * 2
	// presenceGracePeriod buffers offline checks so brief reloads or reconnects
	// do not cause presence flicker.
	presenceGracePeriod = 10 * time.Second
)

const (
	TicketCacheTTL   = 30 * time.Second
	ConnCacheTTL     = 90 * time.Second
	PresenceCacheTTL = 3 * time.Minute
)

// TicketKey returns the Redis key for a single-use WebSocket upgrade ticket.
// Stores: STRING containing a 32-byte binary payload (16-byte userID + 16-byte sessionID).
func TicketKey(tid uuid.UUID) string {
	return "gateway:ticket:" + tid.String() + ":v1"
}

// ConnKey returns the Redis key for a user's active WebSocket routing map.
// Stores: HASH mapping sessionID -> hubID with a per-field TTL (HEXPIRE).
// Hash-tagged by userID for Redis Cluster co-location with PresenceKey.
func ConnKey(uid uuid.UUID) string {
	return "gateway:user:{" + uid.String() + "}:conn:v1"
}

// PresenceKey returns the Redis key for a user's current presence state.
// Stores: STRING encoding the presence integer (refreshed on register/heartbeat).
// Hash-tagged by userID for Redis Cluster co-location with ConnKey.
func PresenceKey(uid uuid.UUID) string {
	return "gateway:user:{" + uid.String() + "}:presence:v1"
}

// PresenceDueKey returns the Redis key for the global offline-check schedule.
// Stores: ZSET mapping userID -> next check timestamp in Unix milliseconds.
func PresenceDueKey() string {
	return "gateway:presence-due:v1"
}

// Cache wraps Redis operations for gateway tickets, session routing, and
// presence state.
type Cache struct {
	client redis.Cmdable
}

// NewCache constructs a Cache backed by client.
func NewCache(client redis.Cmdable) *Cache {
	return &Cache{client: client}
}

// PrintTicket stores a single-use websocket ticket that binds ticketID to the
// given user and session for TicketCacheTTL.
func (c *Cache) PrintTicket(ctx context.Context, ticketID, userID, sessionID uuid.UUID) error {
	var payload [ticketPayloadSize]byte
	copy(payload[:uuidSize], userID[:])
	copy(payload[uuidSize:], sessionID[:])

	if err := c.client.Set(ctx, TicketKey(ticketID), payload[:], TicketCacheTTL).Err(); err != nil {
		return redisx.MapError(err)
	}
	return nil
}

// PunchTicket atomically redeems and deletes a ticket, so it can be used only
// once even under concurrent attempts.
func (c *Cache) PunchTicket(ctx context.Context, id uuid.UUID) (userID, sessionID uuid.UUID, err error) {
	val, err := c.client.GetDel(ctx, TicketKey(id)).Bytes()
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

// registerClientScript maps the session to its hub with a per-field TTL and
// overwrites the user's presence with the caller-settled value.
// KEYS: connKey, presenceKey.
// ARGV: hubID, sessionID, presence, connTTL, presenceTTL (seconds).
// Returns {previousPresence, currentPresence, previousOwner}; absent values are ”.
var registerClientScript = redis.NewScript(`
    local connKey, presenceKey = KEYS[1], KEYS[2]
    local hubID, sessionID, presence = ARGV[1], ARGV[2], ARGV[3]
    local connTTL, presenceTTL = ARGV[4], ARGV[5]

    local prevHubID = redis.call('HGET', connKey, sessionID)
	redis.call('HSET', connKey, sessionID, hubID)
    redis.call('HEXPIRE', connKey, connTTL, 'FIELDS', 1, sessionID)
	
	local prevPresence = redis.call('GET', presenceKey)
    if prevPresence == presence then
        redis.call('EXPIRE', presenceKey, presenceTTL)
    else
        redis.call('SET', presenceKey, presence, 'EX', presenceTTL)
    end

    return { prevPresence or '', presence, prevHubID or '' }
`)

// RegisterClientResult captures the prior and settled state after registering a
// session. PrevHubID is the previous owner only when another hub held the
// session (same-hub reconnects are normalized to uuid.Nil by parseRegisterClientResult).
type RegisterClientResult struct {
	PrevPresence Presence
	NewPresence  Presence
	PrevHubID    uuid.UUID
}

// Register records the session's routing entry, overwrites the user's
// presence with the caller-settled value, and schedules a fallback sweeper
// check.
func (c *Cache) RegisterClient(
	ctx context.Context,
	hubID, userID, sessionID uuid.UUID,
	p Presence,
) (RegisterClientResult, error) {
	result, err := registerClientScript.Run(ctx, c.client,
		[]string{ConnKey(userID), PresenceKey(userID)},
		hubID.String(), sessionID.String(), connectPresence(p).Int(),
		int(ConnCacheTTL/time.Second), int(PresenceCacheTTL/time.Second),
	).StringSlice()
	if err != nil {
		return RegisterClientResult{}, redisx.MapError(err)
	}

	res, err := parseRegisterClientResult(result, hubID)
	if err != nil {
		return RegisterClientResult{}, err
	}

	c.scheduleOfflineCheck(ctx, userID, time.Now().Add(ConnCacheTTL+presenceGracePeriod))
	return res, nil
}

// unregisterClientScript removes sessionID from connKey only if hubID still
// owns it, and reports whether the sessionID was removed and if no sessions remain.
// removed - 0 = sessionID not removed from hash, 1 = sessionID removed from hash
// lastSession - 0 = sessionID not removed or at least one other sessionID in hash,
// 1 = hash is now empty
// KEYS: connKey.
// ARGV: hubID, sessionID.
// Returns {removed, lastSession} as 0/1 integers.
var unregisterClientScript = redis.NewScript(`
    local connKey = KEYS[1]
    local hubID, sessionID = ARGV[1], ARGV[2]

    local prevHubID = redis.call('HGET', connKey, sessionID)
    if not prevHubID or prevHubID ~= hubID then
        return { 0, 0 }
    end

    redis.call('HDEL', connKey, sessionID)
    if redis.call('HLEN', connKey) == 0 then
        return { 1, 1 }
    end
    return { 1, 0 }
`)

// UnregisterClient removes the session from routing. When the last session leaves,
// an offline check is scheduled presenceGracePeriod ahead.
func (c *Cache) UnregisterClient(
	ctx context.Context,
	hubID, userID, sessionID uuid.UUID,
) error {
	reply, err := unregisterClientScript.Run(ctx, c.client,
		[]string{ConnKey(userID)},
		hubID.String(), sessionID.String(),
	).Int64Slice()
	if err != nil {
		return redisx.MapError(err)
	}
	if len(reply) != 2 {
		return redisx.ErrCorrupted.WithCause(
			fmt.Errorf("unregister reply has %d elements, want 2", len(reply)))
	}

	if reply[0] == 1 && reply[1] == 1 { // removed, and it was the last session
		c.scheduleOfflineCheck(ctx, userID, time.Now().Add(presenceGracePeriod))
	}
	return nil
}

// scheduleOfflineCheck sets when the sweeper should next verify the user.
// Failure is degraded, not fatal: the next heartbeat reschedules, and the
// presence key's own TTL keeps reads correct.
func (c *Cache) scheduleOfflineCheck(ctx context.Context, userID uuid.UUID, at time.Time) {
	err := c.client.ZAdd(ctx, PresenceDueKey(), redis.Z{
		Score:  float64(at.UnixMilli()),
		Member: userID.String(),
	}).Err()
	if err != nil {
		redisx.LogDegraded(ctx, "gateway.schedule_offline_check", redisx.MapError(err))
	}
}

// connectPresence normalizes the presence requested at connect time.
// A live connection is never offline, so anything unusable becomes online.
func connectPresence(p Presence) Presence {
	if !p.IsValid() || p.IsOffline() {
		return PresenceOnline
	}
	return p
}

// parseRegisterClientResult decodes the Lua tuple from registerClientScript and
// clears PrevHubID when the previous owner matches newHubID.
func parseRegisterClientResult(r []string, newHubID uuid.UUID) (RegisterClientResult, error) {
	if len(r) != 3 {
		return RegisterClientResult{}, redisx.ErrCorrupted.WithCause(
			fmt.Errorf("register reply has %d elements, want 3", len(r)))
	}

	prevPresence, err := parseStoredPresence(r[0])
	if err != nil {
		return RegisterClientResult{}, err
	}
	newPresence, err := parseStoredPresence(r[1])
	if err != nil {
		return RegisterClientResult{}, err
	}

	res := RegisterClientResult{PrevPresence: prevPresence, NewPresence: newPresence}
	if r[2] != "" {
		prevHubID, err := uuid.Parse(r[2])
		if err != nil {
			return RegisterClientResult{}, redisx.ErrCorrupted.WithCause(err)
		}
		if prevHubID != newHubID {
			res.PrevHubID = prevHubID
		}
	}
	return res, nil
}

// parseStoredPresence decodes a presence value; an absent value means offline.
func parseStoredPresence(s string) (Presence, error) {
	if s == "" {
		return PresenceOffline, nil
	}
	i, err := strconv.Atoi(s)
	if err != nil {
		return PresenceUnknown, redisx.ErrCorrupted.WithCause(err)
	}
	p, err := ParsePresenceInt(i)
	if err != nil {
		return PresenceUnknown, redisx.ErrCorrupted.WithCause(err)
	}
	return p, nil
}

// heartbeatBatch Size caps how many sessions share one pipeline, bounding
// per-round-trip payload size and how long a single call can occupy a
// connection.
const heartbeatBatchSize = 500

// HeartbeatStatus is the outcome of renewing one session. The values match the
// integer codes returned by heartbeatScript.
type HeartbeatStatus int

const (
	// HeartbeatRenewed means the session and the user's presence were renewed.
	HeartbeatRenewed HeartbeatStatus = iota
	// HeartbeatLost means the session's routing entry or the user's presence
	// key no longer exists. The connection cannot be trusted: close it with a
	// resync code so the client reconnects and re-registers.
	HeartbeatLost
	// HeartbeatReplaced means another hub owns the session now. The connection
	// is stale: close it with the session-replaced code.
	HeartbeatReplaced
)

func (s HeartbeatStatus) String() string {
	switch s {
	case HeartbeatRenewed:
		return "renewed"
	case HeartbeatLost:
		return "lost"
	case HeartbeatReplaced:
		return "replaced"
	default:
		return fmt.Sprintf("HeartbeatStatus(%d)", int(s))
	}
}

// heartbeatScript renews a session's routing entry and its user's presence TTL.
// It only renews and reports; it never writes a session or presence value, so
// it cannot resurrect a session that was just unregistered. Anything lost is
// repaired by the client reconnecting through register.
//
// KEYS: connKey, presenceKey.
// ARGV: hubID, sessionID, connTTL, presenceTTL.
// Returns a HeartbeatStatus code: 0 renewed, 1 lost, 2 replaced.
var heartbeatScript = redis.NewScript(`
    local connKey, presenceKey = KEYS[1], KEYS[2]
    local hubID, sessionID = ARGV[1], ARGV[2]
    local connTTL, presenceTTL = ARGV[3], ARGV[4]
 
    local prevHubID = redis.call('HGET', connKey, sessionID)
    if not prevHubID then return 1 end          -- registration lost
    if prevHubID ~= hubID then return 2 end     -- replaced by another hub
 
    redis.call('HEXPIRE', connKey, connTTL, 'FIELDS', 1, sessionID)
    if redis.call('EXPIRE', presenceKey, presenceTTL) == 0 then
        return 1                            -- presence lost
    end
    return 0
`)

// HeartbeatEntry identifies one live session to renew. Entries passed to one
// Heartbeat call must be unique per session.
type HeartbeatEntry struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
}

// HeartbeatOutcome is the per-entry result of Heartbeat. Errors are per entry
// so one failing shard does not discard the rest of the tick. Status is
// meaningful only when Err is nil.
type HeartbeatOutcome struct {
	Status HeartbeatStatus
	Err    error
}

// Heartbeat renews many sessions with one round trip per chunk of
// heartbeatBatch Size: one EVALSHA per session plus a single multi-member ZADD
// that pushes every affected user's offline check forward. The returned slice
// is aligned with entries.
func (c *Cache) Heartbeat(
	ctx context.Context,
	hubID uuid.UUID,
	entries []HeartbeatEntry,
) []HeartbeatOutcome {
	out := make([]HeartbeatOutcome, len(entries))
	for start := 0; start < len(entries); start += heartbeatBatchSize {
		end := min(start+heartbeatBatchSize, len(entries))
		c.heartbeatBatch(ctx, hubID, entries[start:end], out[start:end])
	}
	return out
}

// heartbeatBatch  runs one pipeline. len(entries) must be > 0 and equal len(out).
//
// The ZADD rides in the same pipeline as the scripts. It is not atomic with
// them (the due ZSET is a global key and cannot join a per-user-slot script),
// which is fine: the due time is only a fallback, and the sweeper verifies the
// user before acting. A due time pushed forward for a lost, replaced or failed
// session is therefore harmless.
func (c *Cache) heartbeatBatch(
	ctx context.Context,
	hubID uuid.UUID,
	entries []HeartbeatEntry,
	out []HeartbeatOutcome,
) {
	hub := hubID.String()
	connTTL := int(ConnCacheTTL / time.Second)
	presenceTTL := int(PresenceCacheTTL / time.Second)

	keysFor := func(e HeartbeatEntry) []string {
		return []string{ConnKey(e.UserID), PresenceKey(e.UserID)}
	}
	argsFor := func(e HeartbeatEntry) []any {
		return []any{hub, e.SessionID.String(), connTTL, presenceTTL}
	}

	dueAt := float64(time.Now().Add(ConnCacheTTL + presenceGracePeriod).UnixMilli())
	seen := make(map[uuid.UUID]struct{}, len(entries))
	due := make([]redis.Z, 0, len(entries))

	pipe := c.client.Pipeline()
	cmds := make([]*redis.Cmd, len(entries))
	for i, e := range entries {
		cmds[i] = heartbeatScript.EvalSha(ctx, pipe, keysFor(e), argsFor(e)...)

		if _, dup := seen[e.UserID]; !dup {
			seen[e.UserID] = struct{}{}
			due = append(due, redis.Z{Score: dueAt, Member: e.UserID.String()})
		}
	}
	dueCmd := pipe.ZAdd(ctx, PresenceDueKey(), due...)

	_, _ = pipe.Exec(ctx)

	retry := c.client.Pipeline()
	for i, cmd := range cmds {
		if redis.HasErrorPrefix(cmd.Err(), "NOSCRIPT") {
			cmds[i] = heartbeatScript.Eval(ctx, retry, keysFor(entries[i]), argsFor(entries[i])...)
		}
	}
	if retry.Len() > 0 {
		_, _ = retry.Exec(ctx)
	}

	for i, cmd := range cmds {
		code, err := cmd.Int()
		if err != nil {
			out[i].Err = redisx.MapError(err)
			continue
		}

		status, err := parseHeartbeatStatus(code)
		if err != nil {
			out[i].Err = err
			continue
		}
		out[i].Status = status
	}

	if err := dueCmd.Err(); err != nil {
		redisx.LogDegraded(ctx, "gateway.heartbeat_schedule_offline_check", redisx.MapError(err))
	}
}

// parseHeartbeatStatus validates the integer code returned by heartbeatScript.
func parseHeartbeatStatus(code int) (HeartbeatStatus, error) {
	switch s := HeartbeatStatus(code); s {
	case HeartbeatRenewed, HeartbeatLost, HeartbeatReplaced:
		return s, nil
	}
	return HeartbeatRenewed, redisx.ErrCorrupted.WithCause(
		fmt.Errorf("unexpected heartbeat status code %d", code))
}

// Claim due users by leasing them until ARGV[2].
var claimDueScript = redis.NewScript(`
    local ids = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, ARGV[3])
    for _, id in ipairs(ids) do
        redis.call('ZADD', KEYS[1], ARGV[2], id)
    end
    return ids
`)

// Delete presence if no sessions remain. Returns -1 if still connected.
var expirePresenceScript = redis.NewScript(`
    if redis.call('HLEN', KEYS[1]) > 0 then return -1 end
    local presence = redis.call('GET', KEYS[2])
    redis.call('DEL', KEYS[2])
    return tonumber(presence) or 0
`)

// Remove the entry only if it still holds our lease.
var ackDueScript = redis.NewScript(`
    if tonumber(redis.call('ZSCORE', KEYS[1], ARGV[1])) == tonumber(ARGV[2]) then
        redis.call('ZREM', KEYS[1], ARGV[1])
    end
    return 0
`)

// ClaimDue leases up to limit users whose offline check is due.
func (c *Cache) ClaimDue(ctx context.Context, limit int, lease time.Duration) ([]string, int64, error) {
	now := time.Now()
	until := now.Add(lease).UnixMilli()

	ids, err := claimDueScript.Run(ctx, c.client, []string{PresenceDueKey()},
		now.UnixMilli(), until, limit).StringSlice()
	if err != nil {
		return nil, 0, redisx.MapError(err)
	}
	return ids, until, nil
}

// ExpirePresence reports whether the user has no sessions and should appear to go offline.
func (c *Cache) ExpirePresence(ctx context.Context, userID uuid.UUID) (bool, error) {
	v, err := expirePresenceScript.Run(ctx, c.client,
		[]string{ConnKey(userID), PresenceKey(userID)}).Int()
	if err != nil {
		return false, redisx.MapError(err)
	}
	// A missing value (0) is announced, so a failed broadcast is retried.
	return v != -1 && v != PresenceInvisible.Int(), nil
}

// AckDue removes a finished check.
func (c *Cache) AckDue(ctx context.Context, id string, lease int64) error {
	err := ackDueScript.Run(ctx, c.client, []string{PresenceDueKey()}, id, lease).Err()
	return redisx.MapError(err)
}

const removeBatchSize = 500

// RemoveBatchClients removes this hub's routes and schedules offline checks
// for users left with no sessions.
func (c *Cache) RemoveBatchClients(ctx context.Context, hubID uuid.UUID, refs []ClientRef) error {
	hub := hubID.String()
	var firstErr error

	for batch := range slices.Chunk(refs, removeBatchSize) {
		pipe := c.client.Pipeline()
		cmds := make([]*redis.Cmd, len(batch))
		for i, r := range batch {
			// Eval, not Run: a pipeline can't fall back on NOSCRIPT.
			cmds[i] = unregisterClientScript.Eval(ctx, pipe,
				[]string{ConnKey(r.UserID)}, hub, r.SessionID.String())
		}
		_, _ = pipe.Exec(ctx) // errors are read per command

		dueAt := float64(time.Now().Add(presenceGracePeriod).UnixMilli())
		var due []redis.Z
		for i, cmd := range cmds {
			reply, err := cmd.Int64Slice()
			if err != nil {
				if firstErr == nil {
					firstErr = redisx.MapError(err)
				}
				continue
			}
			if len(reply) == 2 && reply[0] == 1 && reply[1] == 1 {
				due = append(due, redis.Z{Score: dueAt, Member: batch[i].UserID.String()})
			}
		}

		if len(due) > 0 {
			if err := c.client.ZAdd(ctx, PresenceDueKey(), due...).Err(); err != nil && firstErr == nil {
				firstErr = redisx.MapError(err)
			}
		}
	}
	return firstErr
}

const readBatchSize = 500

// GetSessionRoutes returns each connected user's sessionID -> hubID routes.
func (c *Cache) GetSessionRoutes(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]map[uuid.UUID]uuid.UUID, error) {
	routes := make(map[uuid.UUID]map[uuid.UUID]uuid.UUID, len(userIDs))

	for batch := range slices.Chunk(userIDs, readBatchSize) {
		pipe := c.client.Pipeline()
		cmds := make([]*redis.MapStringStringCmd, len(batch))
		for i, id := range batch {
			cmds[i] = pipe.HGetAll(ctx, ConnKey(id))
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, redisx.MapError(err)
		}

		for i, cmd := range cmds {
			for field, value := range cmd.Val() {
				sessionID, sErr := uuid.Parse(field)
				hubID, hErr := uuid.Parse(value)
				if sErr != nil || hErr != nil {
					continue // Skip corrupt entries.
				}
				if routes[batch[i]] == nil {
					routes[batch[i]] = make(map[uuid.UUID]uuid.UUID)
				}
				routes[batch[i]][sessionID] = hubID
			}
		}
	}
	return routes, nil
}

// GetPresence returns the stored presence; apply Public before showing others.
func (c *Cache) GetPresence(ctx context.Context, userID uuid.UUID) (Presence, error) {
	val, err := c.client.Get(ctx, PresenceKey(userID)).Result()
	if errors.Is(err, redis.Nil) {
		return PresenceOffline, nil
	}
	if err != nil {
		return PresenceUnknown, redisx.MapError(err)
	}
	return parseStoredPresence(val)
}

// SetPresence updates a live user's presence and returns the previous one.
// It does nothing and returns PresenceOffline if the user has no presence.
func (c *Cache) SetPresence(ctx context.Context, userID uuid.UUID, p Presence) (Presence, error) {
	prev, err := c.client.SetArgs(ctx, PresenceKey(userID), connectPresence(p).Int(),
		redis.SetArgs{Mode: "XX", TTL: PresenceCacheTTL, Get: true}).Result()
	if errors.Is(err, redis.Nil) {
		return PresenceOffline, nil
	}
	if err != nil {
		return PresenceUnknown, redisx.MapError(err)
	}
	return parseStoredPresence(prev)
}

// GetPresenceByUserIDs returns stored presences; absent users are offline.
func (c *Cache) GetPresenceByUserIDs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]Presence, error) {
	out := make(map[uuid.UUID]Presence, len(userIDs))

	for batch := range slices.Chunk(userIDs, readBatchSize) {
		pipe := c.client.Pipeline()
		cmds := make([]*redis.StringCmd, len(batch))
		for i, id := range batch {
			cmds[i] = pipe.Get(ctx, PresenceKey(id))
		}
		_, _ = pipe.Exec(ctx) // errors are read per command

		for i, cmd := range cmds {
			val, err := cmd.Result()
			if err != nil && !errors.Is(err, redis.Nil) {
				return nil, redisx.MapError(err)
			}
			p, err := parseStoredPresence(val)
			if err != nil {
				p = PresenceOffline // Corrupt values read as offline.
			}
			out[batch[i]] = p
		}
	}
	return out, nil
}
