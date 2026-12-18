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
	// ticketPayloadSize is the stored ticket layout: userID (16 bytes) followed
	// by sessionID (16 bytes).
	uuidSize            = 16
	ticketPayloadSize   = uuidSize * 2
	presenceGracePeriod = 10 * time.Second
)

const (
	TicketCacheTTL   = 30 * time.Second
	ConnCacheTTL     = 90 * time.Second
	PresenceCacheTTL = 90 * time.Second
)

func TicketCacheKey(tid uuid.UUID) string {
	return "gateway:ticket:" + tid.String() + ":v1"
}

func ConnCacheKey(uid uuid.UUID) string {
	return "gateway:conn:{" + uid.String() + "}:v1" // HASH  sessionID -> hubID  (per-field TTL + key TTL)
}

func PresenceCacheKey(uid uuid.UUID) string {
	return "gateway:presence:{" + uid.String() + "}:v1" // STRING  "1"  (TTL, refreshed by heartbeat)
}

func PresenceDueKey() string {
	return "gateway:presence-due:v1" // ZSET: userID -> fire time (unix ms)
}

// PresenceChange is a transition of a user's stored presence. An absent key is PresenceOffline.
type PresenceChange struct {
	Previous, Current Presence
}

// RegisterResult describes the effect of registering a client.
type RegisterResult struct {
	Change PresenceChange
	// ReplacedHub is the other hub that previously owned this session, or
	// uuid.Nil. The caller should tell it to close its connection.
	ReplacedHub uuid.UUID
}

type Cache struct {
	client redis.Cmdable
}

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

// registerClientScript maps the session to its hub and settles the user's presence.
// KEYS: conn, presence. ARGV: hubID, sessionID, requestedPresence, connTTL, presenceTTL (seconds).
// Returns {previousPresence, currentPresence, previousOwner}; absent values are ”.
var registerClientScript = redis.NewScript(`
    local conn, presenceKey = KEYS[1], KEYS[2]
    local field = ARGV[2]

    local prevOwner = redis.call('HGET', conn, field)
    local prevPresence = redis.call('GET', presenceKey)

    -- Other live sessions, not counting this session's previous connection.
    local others = #redis.call('HKEYS', conn)
    if prevOwner then others = others - 1 end

    -- With another device live, keep the presence it already has.
    local current = ARGV[3]
    if others > 0 and prevPresence then current = prevPresence end

    redis.call('HSET', conn, field, ARGV[1])
    redis.call('HEXPIRE', conn, ARGV[4], 'FIELDS', 1, field)
    redis.call('SET', presenceKey, current, 'EX', ARGV[5])

    return { prevPresence or '', current, prevOwner or '' }
`)

// RegisterClient records the session's hub and settles the user's presence.
// It never announces anything: the caller compares the returned change's
// visible values before broadcasting.
func (c *Cache) RegisterClient(
	ctx context.Context,
	hubID, userID, sessionID uuid.UUID,
	p Presence,
) (RegisterResult, error) {
	reply, err := registerClientScript.Run(ctx, c.client,
		[]string{ConnCacheKey(userID), PresenceCacheKey(userID)},
		hubID.String(), sessionID.String(), connectPresence(p).Int(),
		int(ConnCacheTTL/time.Second), int(PresenceCacheTTL/time.Second),
	).StringSlice()
	if err != nil {
		return RegisterResult{}, redisx.MapError(err)
	}

	res, err := parseRegisterReply(reply, hubID)
	if err != nil {
		return RegisterResult{}, err
	}

	// If this user stops heartbeating (hub crash), the sweeper finds them here.
	c.scheduleOfflineCheck(ctx, userID, time.Now().Add(ConnCacheTTL+presenceGracePeriod))
	return res, nil
}

// unregisterClientScript removes the session only if hubID still owns it.
// KEYS: conn. ARGV: hubID, sessionID. Returns {removed, lastSession}.
var unregisterClientScript = redis.NewScript(`
    local owner = redis.call('HGET', KEYS[1], ARGV[2])
    if not owner or owner ~= ARGV[1] then
        return { 0, 0 }
    end

    redis.call('HDEL', KEYS[1], ARGV[2])
    if #redis.call('HKEYS', KEYS[1]) == 0 then
        return { 1, 1 }
    end
    return { 1, 0 }
`)

// UnregisterClient removes the session from routing. It does not announce
// the user as offline: when the last session leaves, an offline check is
// scheduled presenceGracePeriod ahead, so a refresh or brief network dip
// never flickers friends' presence.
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

func parseRegisterReply(r []string, hubID uuid.UUID) (RegisterResult, error) {
	if len(r) != 3 {
		return RegisterResult{}, redisx.ErrCorrupted.WithCause(
			fmt.Errorf("register reply has %d elements, want 3", len(r)))
	}

	prev, err := parseStoredPresence(r[0])
	if err != nil {
		return RegisterResult{}, err
	}
	curr, err := parseStoredPresence(r[1])
	if err != nil {
		return RegisterResult{}, err
	}

	res := RegisterResult{Change: PresenceChange{Previous: prev, Current: curr}}
	if r[2] != "" {
		owner, err := uuid.Parse(r[2])
		if err != nil {
			return RegisterResult{}, redisx.ErrCorrupted.WithCause(err)
		}
		if owner != hubID {
			res.ReplacedHub = owner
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

func (c *Cache) GetBatchUsers(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]map[string]string, error) {
	if len(userIDs) == 0 {
		return make(map[uuid.UUID]map[string]string), nil
	}

	pipe := c.client.Pipeline()
	cmds := make(map[uuid.UUID]*redis.MapStringStringCmd, len(userIDs))

	for _, userID := range userIDs {
		cmds[userID] = pipe.HGetAll(ctx, UserCacheKey(userID))
	}

	_, err := pipe.Exec(ctx)
	if err != nil && err != redis.Nil {
		return nil, redis.NewError(err, redis.ResourceGateway)
	}

	result := make(map[uuid.UUID]map[string]string, len(userIDs))
	for userID, cmd := range cmds {
		res, err := cmd.Result()
		if err != nil && err != redis.Nil {
			continue
		}
		if len(res) > 0 {
			result[userID] = res
		}
	}

	return result, nil
}

var removeBatchClientsScript = redis.NewScript(`
    local userKey = KEYS[1]
    local targetHubID = ARGV[1]
    local ttl = tonumber(ARGV[2])

    -- Get all fields and values from the user hash
    local hashEntries = redis.call('HGETALL', userKey)
    if #hashEntries == 0 then
        return 0
    end

    local fieldsToDelete = {}

    -- HGETALL returns a flat list: {field1, value1, field2, value2, ...}
    for i = 1, #hashEntries, 2 do
        local field = hashEntries[i]
        local val = hashEntries[i+1]

        if field ~= 'presence' then
            if val == targetHubID then
                table.insert(fieldsToDelete, field)
            end
        end
    end

    -- If we found session fields belonging to this hub, remove them
    if #fieldsToDelete > 0 then
        redis.call('HDEL', userKey, unpack(fieldsToDelete))
    end

    -- Check remaining fields (excluding 'presence')
    local remainingLength = redis.call('HLEN', userKey)

    -- If only 'presence' remains (or 0 fields left), drop the user key entirely
    if remainingLength <= 1 then
        redis.call('DEL', userKey)
        return 1 -- User went offline completely
    else
        -- If the user still has sessions on other hubs, refresh TTL
        redis.call('EXPIRE', userKey, ttl)
        return 0
    end
`)

type ClientRef struct {
	UserID    uuid.UUID
	SessionID uuid.UUID
}

func (c *Cache) RemoveBatchClients(ctx context.Context, hubID uuid.UUID, clientRefs []ClientRef) error {
	if len(clientRefs) == 0 {
		return nil
	}

	userHubFields := make(map[uuid.UUID][]string)
	for _, ref := range clientRefs {
		userHubFields[ref.UserID] = append(userHubFields[ref.UserID], ref.SessionID.String())
	}

	userIDs := make([]uuid.UUID, 0, len(userHubFields))
	for userID := range userHubFields {
		userIDs = append(userIDs, userID)
	}

	const batchSize = 500
	for i := 0; i < len(userIDs); i += batchSize {
		end := i + batchSize
		if end > len(userIDs) {
			end = len(userIDs)
		}

		batch := userIDs[i:end]
		pipe := c.client.Pipeline()

		for _, userID := range batch {
			removeBatchClientsScript.Run(
				ctx,
				pipe,
				[]string{UserCacheKey(userID)},
				hubID.String(),
				int(ConnCacheTTL.Seconds()),
			)
		}

		if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
			return redis.NewError(err, redis.ResourceGateway)
		}
	}

	return nil
}

func (c *Cache) GetPresence(ctx context.Context, userID uuid.UUID) (Presence, error) {
	val, err := c.client.HGet(ctx, UserCacheKey(userID), "presence").Result()
	if err != nil {
		if err == redis.Nil {
			return PresenceOffline, nil
		}
		return PresenceOffline, redis.NewError(err, redis.ResourceGateway)
	}

	intVal, err := strconv.Atoi(val)
	if err != nil {
		return PresenceOffline, nil
	}

	presence, err := ParsePresenceInt(intVal)
	if err != nil || !presence.IsValid() {
		return PresenceOffline, nil
	}

	return presence, nil
}

func (c *Cache) SetPresence(ctx context.Context, userID uuid.UUID, p Presence) error {
	parsedPresence := p
	if !parsedPresence.IsValid() {
		parsedPresence = PresenceOnline
	}

	if err := c.client.HSet(ctx, UserCacheKey(userID), "presence", parsedPresence.Int()).Err(); err != nil {
		return redis.NewError(err, redis.ResourceGateway)
	}
	return nil
}

func (c *Cache) GetPresenceByUserIDs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]Presence, error) {
	if len(userIDs) == 0 {
		return make(map[uuid.UUID]Presence), nil
	}

	pipe := c.client.Pipeline()
	cmds := make(map[uuid.UUID]*redis.StringCmd, len(userIDs))

	for _, userID := range userIDs {
		cmds[userID] = pipe.HGet(ctx, UserCacheKey(userID), "presence")
	}

	_, err := pipe.Exec(ctx)
	if err != nil && err != redis.Nil {
		return nil, redis.NewError(err, redis.ResourceGateway)
	}

	result := make(map[uuid.UUID]Presence, len(userIDs))
	for userID, cmd := range cmds {
		val, err := cmd.Result()
		if err != nil {
			result[userID] = PresenceOffline
			continue
		}

		intVal, err := strconv.Atoi(val)
		if err != nil {
			result[userID] = PresenceOffline
			continue
		}

		presence, err := ParsePresenceInt(intVal)
		if err != nil || !presence.IsValid() {
			result[userID] = PresenceOffline
			continue
		}

		result[userID] = presence
	}

	return result, nil
}

func (c *Cache) Heartbeat(ctx context.Context, userID uuid.UUID) error {
	if err := c.client.Expire(ctx, UserCacheKey(userID), ConnCacheTTL).Err(); err != nil {
		return redis.NewError(err, redis.ResourceGateway)
	}
	return nil
}
