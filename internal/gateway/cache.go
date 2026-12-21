package gateway

import (
	"context"
	"fmt"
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

// TicketCacheKey returns the Redis key for a single-use WebSocket upgrade ticket.
// Stores: STRING containing a 32-byte binary payload (16-byte userID + 16-byte sessionID).
func TicketCacheKey(tid uuid.UUID) string {
	return "gateway:ticket:" + tid.String() + ":v1"
}

// ConnCacheKey returns the Redis key for a user's active WebSocket routing map.
// Stores: HASH mapping sessionID -> hubID with a per-field TTL (HEXPIRE).
// Hash-tagged by userID for Redis Cluster co-location with PresenceCacheKey.
func ConnCacheKey(uid uuid.UUID) string {
	return "gateway:conn:{" + uid.String() + "}:v1"
}

// PresenceCacheKey returns the Redis key for a user's current presence state.
// Stores: STRING encoding the presence integer (refreshed on register/heartbeat).
// Hash-tagged by userID for Redis Cluster co-location with ConnCacheKey.
func PresenceCacheKey(uid uuid.UUID) string {
	return "gateway:presence:{" + uid.String() + "}:v1"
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

	if err := c.client.Set(ctx, TicketCacheKey(ticketID), payload[:], TicketCacheTTL).Err(); err != nil {
		return redisx.MapError(err)
	}
	return nil
}

// PunchTicket atomically redeems and deletes a ticket, so it can be used only
// once even under concurrent attempts.
func (c *Cache) PunchTicket(ctx context.Context, id uuid.UUID) (userID, sessionID uuid.UUID, err error) {
	val, err := c.client.GetDel(ctx, TicketCacheKey(id)).Bytes()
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
		[]string{ConnCacheKey(userID), PresenceCacheKey(userID)},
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
		[]string{ConnCacheKey(userID)},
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
		return []string{ConnCacheKey(e.UserID), PresenceCacheKey(e.UserID)}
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

// func (c *Cache) GetBatchUsers(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]map[string]string, error) {
// 	if len(userIDs) == 0 {
// 		return make(map[uuid.UUID]map[string]string), nil
// 	}

// 	pipe := c.client.Pipeline()
// 	cmds := make(map[uuid.UUID]*redis.MapStringStringCmd, len(userIDs))

// 	for _, userID := range userIDs {
// 		cmds[userID] = pipe.HGetAll(ctx, UserCacheKey(userID))
// 	}

// 	_, err := pipe.Exec(ctx)
// 	if err != nil && err != redis.Nil {
// 		return nil, redis.NewError(err, redis.ResourceGateway)
// 	}

// 	result := make(map[uuid.UUID]map[string]string, len(userIDs))
// 	for userID, cmd := range cmds {
// 		res, err := cmd.Result()
// 		if err != nil && err != redis.Nil {
// 			continue
// 		}
// 		if len(res) > 0 {
// 			result[userID] = res
// 		}
// 	}

// 	return result, nil
// }

// var removeBatchClientsScript = redis.NewScript(`
//     local userKey = KEYS[1]
//     local targetHubID = ARGV[1]
//     local ttl = tonumber(ARGV[2])

//     -- Get all fields and values from the user hash
//     local hashEntries = redis.call('HGETALL', userKey)
//     if #hashEntries == 0 then
//         return 0
//     end

//     local fieldsToDelete = {}

//     -- HGETALL returns a flat list: {field1, value1, field2, value2, ...}
//     for i = 1, #hashEntries, 2 do
//         local field = hashEntries[i]
//         local val = hashEntries[i+1]

//         if field ~= 'presence' then
//             if val == targetHubID then
//                 table.insert(fieldsToDelete, field)
//             end
//         end
//     end

//     -- If we found session fields belonging to this hub, remove them
//     if #fieldsToDelete > 0 then
//         redis.call('HDEL', userKey, unpack(fieldsToDelete))
//     end

//     -- Check remaining fields (excluding 'presence')
//     local remainingLength = redis.call('HLEN', userKey)

//     -- If only 'presence' remains (or 0 fields left), drop the user key entirely
//     if remainingLength <= 1 then
//         redis.call('DEL', userKey)
//         return 1 -- User went offline completely
//     else
//         -- If the user still has sessions on other hubs, refresh TTL
//         redis.call('EXPIRE', userKey, ttl)
//         return 0
//     end
// `)

// type ClientRef struct {
// 	UserID    uuid.UUID
// 	SessionID uuid.UUID
// }

// func (c *Cache) RemoveBatchClients(ctx context.Context, hubID uuid.UUID, clientRefs []ClientRef) error {
// 	if len(clientRefs) == 0 {
// 		return nil
// 	}

// 	userHubFields := make(map[uuid.UUID][]string)
// 	for _, ref := range clientRefs {
// 		userHubFields[ref.UserID] = append(userHubFields[ref.UserID], ref.SessionID.String())
// 	}

// 	userIDs := make([]uuid.UUID, 0, len(userHubFields))
// 	for userID := range userHubFields {
// 		userIDs = append(userIDs, userID)
// 	}

// 	const batchSize = 500
// 	for i := 0; i < len(userIDs); i += batchSize {
// 		end := i + batchSize
// 		if end > len(userIDs) {
// 			end = len(userIDs)
// 		}

// 		batch := userIDs[i:end]
// 		pipe := c.client.Pipeline()

// 		for _, userID := range batch {
// 			removeBatchClientsScript.Run(
// 				ctx,
// 				pipe,
// 				[]string{UserCacheKey(userID)},
// 				hubID.String(),
// 				int(ConnCacheTTL.Seconds()),
// 			)
// 		}

// 		if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
// 			return redis.NewError(err, redis.ResourceGateway)
// 		}
// 	}

// 	return nil
// }

// func (c *Cache) GetPresence(ctx context.Context, userID uuid.UUID) (Presence, error) {
// 	val, err := c.client.HGet(ctx, UserCacheKey(userID), "presence").Result()
// 	if err != nil {
// 		if err == redis.Nil {
// 			return PresenceOffline, nil
// 		}
// 		return PresenceOffline, redis.NewError(err, redis.ResourceGateway)
// 	}

// 	intVal, err := strconv.Atoi(val)
// 	if err != nil {
// 		return PresenceOffline, nil
// 	}

// 	presence, err := ParsePresenceInt(intVal)
// 	if err != nil || !presence.IsValid() {
// 		return PresenceOffline, nil
// 	}

// 	return presence, nil
// }

// func (c *Cache) SetPresence(ctx context.Context, userID uuid.UUID, p Presence) error {
// 	parsedPresence := p
// 	if !parsedPresence.IsValid() {
// 		parsedPresence = PresenceOnline
// 	}

// 	if err := c.client.HSet(ctx, UserCacheKey(userID), "presence", parsedPresence.Int()).Err(); err != nil {
// 		return redis.NewError(err, redis.ResourceGateway)
// 	}
// 	return nil
// }

// func (c *Cache) GetPresenceByUserIDs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]Presence, error) {
// 	if len(userIDs) == 0 {
// 		return make(map[uuid.UUID]Presence), nil
// 	}

// 	pipe := c.client.Pipeline()
// 	cmds := make(map[uuid.UUID]*redis.StringCmd, len(userIDs))

// 	for _, userID := range userIDs {
// 		cmds[userID] = pipe.HGet(ctx, UserCacheKey(userID), "presence")
// 	}

// 	_, err := pipe.Exec(ctx)
// 	if err != nil && err != redis.Nil {
// 		return nil, redis.NewError(err, redis.ResourceGateway)
// 	}

// 	result := make(map[uuid.UUID]Presence, len(userIDs))
// 	for userID, cmd := range cmds {
// 		val, err := cmd.Result()
// 		if err != nil {
// 			result[userID] = PresenceOffline
// 			continue
// 		}

// 		intVal, err := strconv.Atoi(val)
// 		if err != nil {
// 			result[userID] = PresenceOffline
// 			continue
// 		}

// 		presence, err := ParsePresenceInt(intVal)
// 		if err != nil || !presence.IsValid() {
// 			result[userID] = PresenceOffline
// 			continue
// 		}

// 		result[userID] = presence
// 	}

// 	return result, nil
// }
