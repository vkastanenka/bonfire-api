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
	connKeyTTL     = 90 * time.Second
	presenceKeyTTL = 3 * time.Minute

	// Delays offline checks so reloads and reconnects don't flicker presence.
	presenceGracePeriod = 10 * time.Second

	// Global ZSET of userID -> next offline check, in Unix milliseconds.
	presenceDueKey = "gateway:presence-due:v1"

	// Maximum items per pipeline, bounding the size of each round trip.
	heartbeatBatchSize = 500
	removeBatchSize    = 500
	readBatchSize      = 500
)

// connKey is a HASH of sessionID -> hubID with per-field TTLs.
// The {userID} hash tag keeps it in the same cluster slot as presenceKey.
func connKey(userID uuid.UUID) string {
	return "gateway:user:{" + userID.String() + "}:conn:v1"
}

// presenceKey is a STRING holding the user's presence as an integer.
func presenceKey(userID uuid.UUID) string {
	return "gateway:user:{" + userID.String() + "}:presence:v1"
}

// registerScript routes a session to a hub and sets the user's presence.
// KEYS: connKey, presenceKey.
// ARGV: hubID, sessionID, presence, connTTL, presenceTTL (seconds).
// Returns {prevPresence, presence, prevHubID}; absent values are empty strings.
var registerScript = redis.NewScript(`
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

// heartbeatScript renews a session's route and its user's presence TTL. It never
// writes values, so it cannot resurrect an unregistered session.
// KEYS: connKey, presenceKey.
// ARGV: hubID, sessionID, connTTL, presenceTTL (seconds).
// Returns a heartbeatStatus code.
var heartbeatScript = redis.NewScript(`
	local connKey, presenceKey = KEYS[1], KEYS[2]
	local hubID, sessionID = ARGV[1], ARGV[2]
	local connTTL, presenceTTL = ARGV[3], ARGV[4]

	local prevHubID = redis.call('HGET', connKey, sessionID)
	if not prevHubID then return 1 end          -- registration lost
	if prevHubID ~= hubID then return 2 end     -- replaced by another hub

	redis.call('HEXPIRE', connKey, connTTL, 'FIELDS', 1, sessionID)
	if redis.call('EXPIRE', presenceKey, presenceTTL) == 0 then
		return 1                                -- presence lost
	end
	return 0
`)

// unregisterScript removes a session only if hubID still owns it.
// KEYS: connKey.
// ARGV: hubID, sessionID.
// Returns {removed, lastSession} as 0/1 integers.
var unregisterScript = redis.NewScript(`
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

// claimDueScript leases due users until ARGV[2].
var claimDueScript = redis.NewScript(`
	local ids = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, ARGV[3])
	for _, id in ipairs(ids) do
		redis.call('ZADD', KEYS[1], ARGV[2], id)
	end
	return ids
`)

// expirePresenceScript deletes presence if no sessions remain.
// Returns -1 if still connected, else the deleted presence or 0.
var expirePresenceScript = redis.NewScript(`
	if redis.call('HLEN', KEYS[1]) > 0 then return -1 end
	local presence = redis.call('GET', KEYS[2])
	redis.call('DEL', KEYS[2])
	return tonumber(presence) or 0
`)

// ackDueScript removes an entry only if it still holds our lease.
var ackDueScript = redis.NewScript(`
	if tonumber(redis.call('ZSCORE', KEYS[1], ARGV[1])) == tonumber(ARGV[2]) then
		redis.call('ZREM', KEYS[1], ARGV[1])
	end
	return 0
`)

// SessionStore holds session routes and presence state in Redis.
type SessionStore struct {
	client redis.Cmdable
}

// NewSessionStore returns a SessionStore backed by client.
func NewSessionStore(client redis.Cmdable) *SessionStore {
	return &SessionStore{client: client}
}

// registerResult is the state before and after registering a session.
type registerResult struct {
	prevPresence Presence
	newPresence  Presence
	prevHubID    uuid.UUID // Set only if a different hub held the session.
}

// heartbeatStatus values match the codes returned by heartbeatScript.
type heartbeatStatus int

const (
	heartbeatRenewed  heartbeatStatus = iota // Route and presence were renewed.
	heartbeatLost                            // Route or presence is gone; client must resync.
	heartbeatReplaced                        // Another hub owns the session.
)

func (h heartbeatStatus) String() string {
	switch h {
	case heartbeatRenewed:
		return "renewed"
	case heartbeatLost:
		return "lost"
	case heartbeatReplaced:
		return "replaced"
	default:
		return fmt.Sprintf("heartbeatStatus(%d)", int(h))
	}
}

// heartbeatEntry identifies a session to renew.
type heartbeatEntry struct {
	userID    uuid.UUID
	sessionID uuid.UUID
}

// heartbeatOutcome is the result for one entry. status is valid only if err is nil.
type heartbeatOutcome struct {
	status heartbeatStatus
	err    error
}

// clientRef identifies a session to remove.
type clientRef struct {
	userID    uuid.UUID
	sessionID uuid.UUID
}

// register records a session's route and presence, then schedules a
// fallback offline check.
func (s *SessionStore) register(
	ctx context.Context,
	hubID, userID, sessionID uuid.UUID,
	p Presence,
) (registerResult, error) {
	reply, err := registerScript.Run(ctx, s.client,
		[]string{connKey(userID), presenceKey(userID)},
		hubID.String(), sessionID.String(), connectPresence(p).Int(),
		int(connKeyTTL/time.Second), int(presenceKeyTTL/time.Second),
	).StringSlice()
	if err != nil {
		return registerResult{}, redisx.MapError(err)
	}

	res, err := parseRegisterResult(reply, hubID)
	if err != nil {
		return registerResult{}, err
	}

	s.scheduleOfflineCheck(ctx, userID, time.Now().Add(connKeyTTL+presenceGracePeriod))
	return res, nil
}

// unregister removes a session's route. If it was the user's last,
// an offline check is scheduled after presenceGracePeriod.
func (s *SessionStore) unregister(ctx context.Context, hubID, userID, sessionID uuid.UUID) error {
	reply, err := unregisterScript.Run(ctx, s.client,
		[]string{connKey(userID)},
		hubID.String(), sessionID.String(),
	).Int64Slice()
	if err != nil {
		return redisx.MapError(err)
	}
	if len(reply) != 2 {
		return redisx.ErrCorrupted.WithCause(
			fmt.Errorf("unregister reply has %d elements, want 2", len(reply)))
	}

	if reply[0] == 1 && reply[1] == 1 {
		s.scheduleOfflineCheck(ctx, userID, time.Now().Add(presenceGracePeriod))
	}
	return nil
}

// unregisterAll unregisters many sessions from a hub, returning the first error.
func (s *SessionStore) unregisterAll(ctx context.Context, hubID uuid.UUID, refs []clientRef) error {
	hub := hubID.String()
	var firstErr error

	for batch := range slices.Chunk(refs, removeBatchSize) {
		pipe := s.client.Pipeline()
		cmds := make([]*redis.Cmd, len(batch))
		for i, r := range batch {
			// Eval, not Run: a pipeline can't fall back on NOSCRIPT.
			cmds[i] = unregisterScript.Eval(ctx, pipe,
				[]string{connKey(r.userID)}, hub, r.sessionID.String())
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
				due = append(due, redis.Z{Score: dueAt, Member: batch[i].userID.String()})
			}
		}

		if len(due) > 0 {
			if err := s.client.ZAdd(ctx, presenceDueKey, due...).Err(); err != nil && firstErr == nil {
				firstErr = redisx.MapError(err)
			}
		}
	}
	return firstErr
}

// heartbeat renews sessions in batches. Entries must be unique per session.
// The result is aligned with entries, so one failure doesn't discard the rest.
func (s *SessionStore) heartbeat(
	ctx context.Context,
	hubID uuid.UUID,
	entries []heartbeatEntry,
) []heartbeatOutcome {
	out := make([]heartbeatOutcome, len(entries))
	for start := 0; start < len(entries); start += heartbeatBatchSize {
		end := min(start+heartbeatBatchSize, len(entries))
		s.heartbeatBatch(ctx, hubID, entries[start:end], out[start:end])
	}
	return out
}

// heartbeatBatch runs one pipeline. entries must be non-empty and match out in length.
//
// The ZADD is not atomic with the scripts because the due set is a global key.
// That is safe: the sweeper verifies each user before acting.
func (s *SessionStore) heartbeatBatch(
	ctx context.Context,
	hubID uuid.UUID,
	entries []heartbeatEntry,
	out []heartbeatOutcome,
) {
	hub := hubID.String()
	connSecs := int(connKeyTTL / time.Second)
	presenceSecs := int(presenceKeyTTL / time.Second)

	keysFor := func(e heartbeatEntry) []string {
		return []string{connKey(e.userID), presenceKey(e.userID)}
	}
	argsFor := func(e heartbeatEntry) []any {
		return []any{hub, e.sessionID.String(), connSecs, presenceSecs}
	}

	dueAt := float64(time.Now().Add(connKeyTTL + presenceGracePeriod).UnixMilli())
	seen := make(map[uuid.UUID]struct{}, len(entries))
	due := make([]redis.Z, 0, len(entries))

	pipe := s.client.Pipeline()
	cmds := make([]*redis.Cmd, len(entries))
	for i, e := range entries {
		cmds[i] = heartbeatScript.EvalSha(ctx, pipe, keysFor(e), argsFor(e)...)

		if _, dup := seen[e.userID]; !dup {
			seen[e.userID] = struct{}{}
			due = append(due, redis.Z{Score: dueAt, Member: e.userID.String()})
		}
	}
	dueCmd := pipe.ZAdd(ctx, presenceDueKey, due...)
	_, _ = pipe.Exec(ctx) // errors are read per command

	// Resend any script the server hadn't cached.
	retry := s.client.Pipeline()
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
			out[i].err = redisx.MapError(err)
			continue
		}
		out[i].status, out[i].err = parseHeartbeatStatus(code)
	}

	if err := dueCmd.Err(); err != nil {
		redisx.LogDegraded(ctx, "gateway.heartbeat_schedule_offline_check", redisx.MapError(err))
	}
}

// GetPresence returns a user's stored presence. Apply Public before showing others.
func (s *SessionStore) GetPresence(ctx context.Context, userID uuid.UUID) (Presence, error) {
	val, err := s.client.Get(ctx, presenceKey(userID)).Result()
	if errors.Is(err, redis.Nil) {
		return PresenceOffline, nil
	}
	if err != nil {
		return PresenceUnknown, redisx.MapError(err)
	}
	return parseStoredPresence(val)
}

// GetPresenceByUserIDs returns stored presences. Absent or corrupt values are offline.
func (s *SessionStore) GetPresenceByUserIDs(
	ctx context.Context,
	userIDs []uuid.UUID,
) (map[uuid.UUID]Presence, error) {
	out := make(map[uuid.UUID]Presence, len(userIDs))

	for batch := range slices.Chunk(userIDs, readBatchSize) {
		pipe := s.client.Pipeline()
		cmds := make([]*redis.StringCmd, len(batch))
		for i, id := range batch {
			cmds[i] = pipe.Get(ctx, presenceKey(id))
		}
		_, _ = pipe.Exec(ctx) // errors are read per command

		for i, cmd := range cmds {
			val, err := cmd.Result()
			if err != nil && !errors.Is(err, redis.Nil) {
				return nil, redisx.MapError(err)
			}
			p, err := parseStoredPresence(val)
			if err != nil {
				p = PresenceOffline
			}
			out[batch[i]] = p
		}
	}
	return out, nil
}

// getSessionRoutes returns sessionID -> hubID routes for each connected user.
func (s *SessionStore) getSessionRoutes(
	ctx context.Context,
	userIDs []uuid.UUID,
) (map[uuid.UUID]map[uuid.UUID]uuid.UUID, error) {
	routes := make(map[uuid.UUID]map[uuid.UUID]uuid.UUID, len(userIDs))

	for batch := range slices.Chunk(userIDs, readBatchSize) {
		pipe := s.client.Pipeline()
		cmds := make([]*redis.MapStringStringCmd, len(batch))
		for i, id := range batch {
			cmds[i] = pipe.HGetAll(ctx, connKey(id))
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

// setPresence updates a live user's presence and returns the previous one.
// It does nothing and returns PresenceOffline if the user has no presence.
func (s *SessionStore) setPresence(ctx context.Context, userID uuid.UUID, p Presence) (Presence, error) {
	prev, err := s.client.SetArgs(ctx, presenceKey(userID), connectPresence(p).Int(),
		redis.SetArgs{Mode: "XX", TTL: presenceKeyTTL, Get: true}).Result()
	if errors.Is(err, redis.Nil) {
		return PresenceOffline, nil
	}
	if err != nil {
		return PresenceUnknown, redisx.MapError(err)
	}
	return parseStoredPresence(prev)
}

// expirePresence reports whether an offline update should be announced.
func (s *SessionStore) expirePresence(ctx context.Context, userID uuid.UUID) (bool, error) {
	v, err := expirePresenceScript.Run(ctx, s.client,
		[]string{connKey(userID), presenceKey(userID)}).Int()
	if err != nil {
		return false, redisx.MapError(err)
	}
	// A missing value (0) is announced, so a failed broadcast is retried.
	return v != -1 && v != PresenceInvisible.Int(), nil
}

// claimDue leases up to limit users whose offline check is due.
func (s *SessionStore) claimDue(ctx context.Context, limit int, lease time.Duration) ([]string, int64, error) {
	now := time.Now()
	until := now.Add(lease).UnixMilli()

	ids, err := claimDueScript.Run(ctx, s.client, []string{presenceDueKey},
		now.UnixMilli(), until, limit).StringSlice()
	if err != nil {
		return nil, 0, redisx.MapError(err)
	}
	return ids, until, nil
}

// ackDue removes a finished check.
func (s *SessionStore) ackDue(ctx context.Context, id string, lease int64) error {
	err := ackDueScript.Run(ctx, s.client, []string{presenceDueKey}, id, lease).Err()
	return redisx.MapError(err)
}

// scheduleOfflineCheck sets when the sweeper should next verify a user.
// Failure is only logged: heartbeats reschedule, and presence has its own TTL.
func (s *SessionStore) scheduleOfflineCheck(ctx context.Context, userID uuid.UUID, at time.Time) {
	err := s.client.ZAdd(ctx, presenceDueKey, redis.Z{
		Score:  float64(at.UnixMilli()),
		Member: userID.String(),
	}).Err()
	if err != nil {
		redisx.LogDegraded(ctx, "gateway.schedule_offline_check", redisx.MapError(err))
	}
}

// connectPresence normalizes a requested presence. A live connection is never
// offline, so offline or invalid values become online.
func connectPresence(p Presence) Presence {
	if !p.IsValid() || p.IsOffline() {
		return PresenceOnline
	}
	return p
}

// parseRegisterResult decodes the reply from registerScript.
func parseRegisterResult(reply []string, newHubID uuid.UUID) (registerResult, error) {
	if len(reply) != 3 {
		return registerResult{}, redisx.ErrCorrupted.WithCause(
			fmt.Errorf("register reply has %d elements, want 3", len(reply)))
	}

	prev, err := parseStoredPresence(reply[0])
	if err != nil {
		return registerResult{}, err
	}
	current, err := parseStoredPresence(reply[1])
	if err != nil {
		return registerResult{}, err
	}

	res := registerResult{prevPresence: prev, newPresence: current}
	if reply[2] != "" {
		prevHubID, err := uuid.Parse(reply[2])
		if err != nil {
			return registerResult{}, redisx.ErrCorrupted.WithCause(err)
		}
		if prevHubID != newHubID {
			res.prevHubID = prevHubID
		}
	}
	return res, nil
}

// parseStoredPresence decodes a presence value. An empty value means offline.
func parseStoredPresence(val string) (Presence, error) {
	if val == "" {
		return PresenceOffline, nil
	}
	i, err := strconv.Atoi(val)
	if err != nil {
		return PresenceUnknown, redisx.ErrCorrupted.WithCause(err)
	}
	p, err := ParsePresenceInt(i)
	if err != nil {
		return PresenceUnknown, redisx.ErrCorrupted.WithCause(err)
	}
	return p, nil
}

// parseHeartbeatStatus validates a code returned by heartbeatScript.
func parseHeartbeatStatus(code int) (heartbeatStatus, error) {
	switch s := heartbeatStatus(code); s {
	case heartbeatRenewed, heartbeatLost, heartbeatReplaced:
		return s, nil
	}
	return heartbeatRenewed, redisx.ErrCorrupted.WithCause(
		fmt.Errorf("unexpected heartbeat status code %d", code))
}
