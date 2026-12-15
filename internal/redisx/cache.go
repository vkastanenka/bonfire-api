package redisx

import (
	"context"
	"errors"
	"math/rand/v2"
	"strconv"
	"time"
	"unsafe"

	"github.com/google/uuid"
	redisdriver "github.com/redis/go-redis/v9"
)

var maxBatchSize = 500

type CacheItem struct {
	Key   string
	Value []byte
}

// GetAndUnmarshal fetches raw bytes from Redis and unmarshals them into a domain model.
func GetAndUnmarshal[T any](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
	unmarshalFn func([]byte) (*T, error),
) (*T, error) {
	rBytes, found, err := getKey(ctx, resource, client, key)
	if err != nil || !found {
		return nil, err
	}

	uResource, err := unmarshalFn(rBytes)
	if err != nil {
		_ = client.Del(ctx, key).Err()
		return nil, ErrResourceUnmarshalFailed().
			Meta("resource", resource.String()).
			Meta("key", key).
			Wrap(err)
	}

	return uResource, nil
}

// MarshalAndSet marshals a domain entity using the provided marshal function and writes it to
func MarshalAndSet[T any](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
	entity *T,
	ttl time.Duration,
	marshalFn func(*T) ([]byte, error),
) error {
	bytes, err := marshalFn(entity)
	if err != nil {
		return ErrResourceMarshalFailed().
			Meta("resource", resource.String()).
			Meta("key", key).
			Wrap(err)
	}

	if err := client.Set(ctx, key, bytes, ttl).Err(); err != nil {
		return NewError(err, resource)
	}

	return nil
}

// Delete removes a single Redis key and wraps any Redis error with resource context.
func Delete(
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
) error {
	if err := client.Del(ctx, key).Err(); err != nil {
		return NewError(err, resource)
	}
	return nil
}

// GetAndUnmarshalBatch generic helper that fetches keys using MGET in chunks.
func GetAndUnmarshalBatch[K comparable, T any](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	keyFn func(K) string,
	identifiers []K,
	unmarshalFn func([]byte) (*T, error),
) (map[K]*T, []K, error) {
	found := make(map[K]*T, len(identifiers))
	missing := make([]K, 0, len(identifiers))
	var corrupted []string

	for i := 0; i < len(identifiers); i += maxBatchSize {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}

		end := min(i+maxBatchSize, len(identifiers))
		idChunk := identifiers[i:end]

		keyChunk := make([]string, len(idChunk))
		for k, id := range idChunk {
			keyChunk[k] = keyFn(id)
		}

		vals, err := getBatchKeys(ctx, resource, client, keyChunk)
		if err != nil {
			return nil, nil, err
		}

		for j, raw := range vals {
			id := idChunk[j]
			key := keyChunk[j]

			data, ok := toBytes(raw)
			if !ok || len(data) == 0 {
				missing = append(missing, id)
				continue
			}

			entity, err := unmarshalFn(data)
			if err != nil {
				corrupted = append(corrupted, key)
				missing = append(missing, id)
				continue
			}

			found[id] = entity
		}
	}

	if len(corrupted) > 0 {
		_ = deleteBatchKeys(ctx, client, resource, corrupted)
	}

	return found, missing, nil
}

// MarshalAndSetBatch generic helper that marshals a map of entities and writes them in chunks using pipelines.
func MarshalAndSetBatch[K comparable, T any](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	keyFn func(K) string,
	entities map[K]*T,
	ttl time.Duration,
	marshalFn func(*T) ([]byte, error),
) error {
	if len(entities) == 0 {
		return nil
	}

	items := make([]CacheItem, 0, len(entities))
	for id, entity := range entities {
		if err := ctx.Err(); err != nil {
			return err
		}

		if entity == nil {
			continue
		}

		data, err := marshalFn(entity)
		if err != nil {
			return ErrResourceMarshalFailed().
				Meta("resource", resource.String()).
				Wrap(err)
		}

		items = append(items, CacheItem{
			Key:   keyFn(id),
			Value: data,
		})
	}

	if len(items) == 0 {
		return nil
	}

	for i := 0; i < len(items); i += maxBatchSize {
		if err := ctx.Err(); err != nil {
			return err
		}

		end := min(i+maxBatchSize, len(items))
		chunk := items[i:end]

		pipe := client.Pipeline()
		for _, item := range chunk {
			pipe.Set(ctx, item.Key, item.Value, ttl)
		}

		if _, err := pipe.Exec(ctx); err != nil {
			return NewError(err, resource)
		}
	}

	return nil
}

// DeleteBatch transforms typed domain identifiers into Redis keys and passes them to deleteBatchKeys.
func DeleteBatch[K comparable](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	keyFn func(K) string,
	identifiers []K,
) error {
	keys := make([]string, len(identifiers))
	for i, id := range identifiers {
		keys[i] = keyFn(id)
	}

	return deleteBatchKeys(ctx, client, resource, keys)
}

// deleteBatchKeys handles chunked batch deletion natively without pipeline overhead.
func deleteBatchKeys(ctx context.Context, client redisdriver.Cmdable, resource Resource, keys []string) error {
	for i := 0; i < len(keys); i += maxBatchSize {
		if err := ctx.Err(); err != nil {
			return err
		}

		end := min(i+maxBatchSize, len(keys))
		chunk := keys[i:end]

		if err := client.Del(ctx, chunk...).Err(); err != nil {
			return NewError(err, resource)
		}
	}
	return nil
}

// getKey handles standard Redis Get, cache-miss checks, and resource error wrapping.
func getKey(ctx context.Context, resource Resource, client redisdriver.Cmdable, key string) ([]byte, bool, error) {
	data, err := client.Get(ctx, key).Bytes()
	if IsCacheMiss(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, NewError(err, resource)
	}
	return data, true, nil
}

// getBatchKeys retrieves raw values for a slice of keys via MGet.
func getBatchKeys(ctx context.Context, resource Resource, client redisdriver.Cmdable, keys []string) ([]any, error) {
	vals, err := client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, NewError(err, resource)
	}
	return vals, nil
}

// toBytes converts an MGet interface result into a byte slice without heap allocation for strings.
func toBytes(raw any) ([]byte, bool) {
	if raw == nil {
		return nil, false
	}
	switch v := raw.(type) {
	case string:
		if len(v) == 0 {
			return nil, false
		}
		return unsafe.Slice(unsafe.StringData(v), len(v)), true
	case []byte:
		if len(v) == 0 {
			return nil, false
		}
		return v, true
	default:
		return nil, false
	}
}

// GetSetIDs retrieves members from a Redis Set key and parses them into uuid.UUID slices.
func GetSetIDs(
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
) ([]uuid.UUID, error) {
	members, err := client.SMembers(ctx, key).Result()
	if IsCacheMiss(err) {
		return nil, nil
	}
	if err != nil {
		return nil, NewError(err, resource)
	}
	if len(members) == 0 {
		return nil, nil
	}

	ids := make([]uuid.UUID, 0, len(members))
	for _, m := range members {
		id, err := uuid.Parse(m)
		if err != nil {
			continue
		}
		ids = append(ids, id)
	}

	return ids, nil
}

// SetSetIDs atomically replaces a Redis Set key in a pipeline.
func SetSetIDs(
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
	ids []uuid.UUID,
	ttl time.Duration,
) error {
	if len(ids) == 0 {
		if err := client.Del(ctx, key).Err(); err != nil {
			return NewError(err, resource)
		}
		return nil
	}

	members := make([]any, len(ids))
	for i, id := range ids {
		members[i] = id.String()
	}

	_, err := client.TxPipelined(ctx, func(pipe redisdriver.Pipeliner) error {
		pipe.Del(ctx, key)
		pipe.SAdd(ctx, key, members...)
		pipe.Expire(ctx, key, ttl)
		return nil
	})
	if err != nil {
		return NewError(err, resource)
	}

	return nil
}

// addToSetIDs adds one or more UUIDs to a single Redis Set and sets TTL.
func addToSetIDs(
	ctx context.Context,
	resource Resource,
	client redisdriver.Cmdable,
	key string,
	ttl time.Duration,
	ids ...uuid.UUID,
) error {
	if len(ids) == 0 {
		return nil
	}

	members := make([]any, len(ids))
	for i, id := range ids {
		members[i] = id.String()
	}

	_, err := client.TxPipelined(ctx, func(pipe redisdriver.Pipeliner) error {
		pipe.SAdd(ctx, key, members...)
		pipe.Expire(ctx, key, ttl)
		return nil
	})
	if err != nil {
		return NewError(err, resource)
	}

	return nil
}

// addToSetIDsPipelined adds UUIDs to multiple set keys with a shared TTL in a single pipeline execution.
func addToSetIDsPipelined(
	ctx context.Context,
	resource Resource,
	client redisdriver.Cmdable,
	additions map[string][]uuid.UUID,
	ttl time.Duration,
) error {
	if len(additions) == 0 {
		return nil
	}

	pipe := client.Pipeline()
	for key, ids := range additions {
		if len(ids) == 0 {
			continue
		}
		members := make([]any, len(ids))
		for i, id := range ids {
			members[i] = id.String()
		}
		pipe.SAdd(ctx, key, members...)
		pipe.Expire(ctx, key, ttl)
	}

	if _, err := pipe.Exec(ctx); err != nil {
		return NewError(err, resource)
	}

	return nil
}

// removeFromSetIDs removes one or more UUIDs from a single Redis Set.
func removeFromSetIDs(
	ctx context.Context,
	resource Resource,
	client redisdriver.Cmdable,
	key string,
	ids ...uuid.UUID,
) error {
	if len(ids) == 0 {
		return nil
	}

	members := make([]any, len(ids))
	for i, id := range ids {
		members[i] = id.String()
	}

	if err := client.SRem(ctx, key, members...).Err(); err != nil {
		return NewError(err, resource)
	}

	return nil
}

// removeFromSetIDsPipelined handles bulk removals across multiple set keys in one pipeline trip.
func removeFromSetIDsPipelined(
	ctx context.Context,
	resource Resource,
	client redisdriver.Cmdable,
	removals map[string][]uuid.UUID,
) error {
	if len(removals) == 0 {
		return nil
	}

	pipe := client.Pipeline()
	for key, ids := range removals {
		if len(ids) == 0 {
			continue
		}
		members := make([]any, len(ids))
		for i, id := range ids {
			members[i] = id.String()
		}
		pipe.SRem(ctx, key, members...)
	}

	if _, err := pipe.Exec(ctx); err != nil {
		return NewError(err, resource)
	}

	return nil
}

// deleteSet explicitly deletes a set index key.
func deleteSet(
	ctx context.Context,
	resource Resource,
	client redisdriver.Cmdable,
	key string,
) error {
	if err := client.Del(ctx, key).Err(); err != nil {
		return NewError(err, resource)
	}
	return nil
}

// DeleteSetPipelined deletes multiple keys in a single Redis pipeline.
func DeleteSetPipelined(
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	keys []string,
) error {
	if len(keys) == 0 {
		return nil
	}

	pipe := client.Pipeline()
	for _, key := range keys {
		pipe.Del(ctx, key)
	}

	if _, err := pipe.Exec(ctx); err != nil {
		return NewError(err, resource)
	}

	return nil
}

// LoadedField marks a hash as fully populated; it can never collide with a UUID field.
const LoadedField = "_loaded"

// maxLoadedHashFields is a safety net above the hash map limit; larger sets skip the cache.
const maxLoadedHashFields = 2000

// ReplaceLoadedHash atomically replaces the hash at key with data plus the LoadedField sentinel.
// It never merges, a nil or empty data map caches "loaded but empty", ttl must be > 0,
// and data larger than maxLoadedHashFields is rejected so callers can fall back to the DB.
// The stored TTL is ttl plus up to 20% jitter.
func ReplaceLoadedHash[T any](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
	data map[uuid.UUID]*T,
	ttl time.Duration,
	marshalFn func(*T) ([]byte, error),
) error {
	if err := validateTTL(resource, key, ttl); err != nil {
		return err
	}
	if err := validateHashSize(resource, key, len(data)); err != nil {
		return err
	}

	args, err := encodeFields(resource, key, data, marshalFn)
	if err != nil {
		return err
	}
	args = append(args, LoadedField, "1")

	pipe := client.TxPipeline()
	pipe.Unlink(ctx, key)
	pipe.HSet(ctx, key, args...)
	pipe.Expire(ctx, key, jitterTTL(ttl))
	if _, err := pipe.Exec(ctx); err != nil {
		return NewError(err, resource)
	}
	return nil
}

// GetLoadedHash reads a hash written by ReplaceLoadedHash.
// loaded=false means cold (missing key or no sentinel): fall back to the DB and repopulate.
// loaded=true with an empty map means the hash was fully loaded and has no entries.
// Any undecodable field returns an error rather than a partial result.
func GetLoadedHash[T any](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
	unmarshalFn func([]byte) (*T, error),
) (map[uuid.UUID]*T, bool, error) {
	raw, err := client.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, false, NewError(err, resource)
	}

	// No sentinel means cold or partial, so never trust the contents.
	if _, ok := raw[LoadedField]; !ok {
		return nil, false, nil
	}

	data := make(map[uuid.UUID]*T, len(raw)-1) // -1 for the sentinel
	for field, val := range raw {
		if field == LoadedField {
			continue
		}
		id, entity, err := decodeField(resource, key, field, val, unmarshalFn)
		if err != nil {
			return nil, false, err
		}
		data[id] = entity
	}
	return data, true, nil
}

// Remove deletes keys without blocking Redis; missing keys are not an error.
func Remove(ctx context.Context, client redisdriver.Cmdable, resource Resource, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	if err := client.Unlink(ctx, keys...).Err(); err != nil {
		return NewError(err, resource)
	}
	return nil
}

// encodeField validates and marshals one hash entry; errors carry resource, key and field.
func encodeField[T any](
	resource Resource,
	key string,
	id uuid.UUID,
	entity *T,
	marshalFn func(*T) ([]byte, error),
) ([]byte, error) {
	if entity == nil {
		return nil, ErrResourceNil().
			Meta("resource", resource.String()).
			Meta("key", key).
			Meta("field", id.String())
	}
	raw, err := marshalFn(entity)
	if err != nil {
		return nil, ErrResourceMarshalFailed().
			Meta("resource", resource.String()).
			Meta("key", key).
			Meta("field", id.String()).
			Wrap(err)
	}
	return raw, nil
}

// encodeFields returns flat HSET args (field, value, ...) without the sentinel.
func encodeFields[T any](
	resource Resource,
	key string,
	data map[uuid.UUID]*T,
	marshalFn func(*T) ([]byte, error),
) ([]any, error) {
	args := make([]any, 0, (len(data)+1)*2) // +1 leaves room for a sentinel
	for id, entity := range data {
		raw, err := encodeField(resource, key, id, entity, marshalFn)
		if err != nil {
			return nil, err
		}
		args = append(args, id.String(), raw)
	}
	return args, nil
}

// decodeField parses one hash entry; errors carry resource, key and field.
func decodeField[T any](
	resource Resource,
	key string,
	field string,
	raw string,
	unmarshalFn func([]byte) (*T, error),
) (uuid.UUID, *T, error) {
	id, err := uuid.Parse(field)
	if err != nil {
		return uuid.Nil, nil, ErrResourceInvalidField().
			Meta("resource", resource.String()).
			Meta("key", key).
			Meta("field", field).
			Wrap(err)
	}
	entity, err := unmarshalFn([]byte(raw))
	if err != nil {
		return uuid.Nil, nil, ErrResourceUnmarshalFailed().
			Meta("resource", resource.String()).
			Meta("key", key).
			Meta("field", field).
			Wrap(err)
	}
	if entity == nil {
		return uuid.Nil, nil, ErrResourceNil().
			Meta("resource", resource.String()).
			Meta("key", key).
			Meta("field", field)
	}
	return id, entity, nil
}

// jitterTTL adds up to 20% so keys written together don't expire together.
func jitterTTL(ttl time.Duration) time.Duration {
	spread := int64(ttl / 5)
	if spread <= 0 {
		return ttl
	}
	return ttl + time.Duration(rand.Int64N(spread))
}

// validateTTL returns an error if a provided TTL is not greater than 0.
func validateTTL(resource Resource, key string, ttl time.Duration) error {
	if ttl <= 0 {
		return ErrResourceInvalidTTL().
			Meta("resource", resource.String()).
			Meta("key", key).
			Meta("ttl", ttl.String())
	}
	return nil
}

// validateHashSize returns an error if a hash has more fields than maxLoadedHashFields.
func validateHashSize(resource Resource, key string, fields int) error {
	if fields > maxLoadedHashFields {
		return ErrResourceTooLarge().
			Meta("resource", resource.String()).
			Meta("key", key).
			Meta("fields", strconv.Itoa(fields)).
			Meta("max", strconv.Itoa(maxLoadedHashFields))
	}
	return nil
}

/*
OLD
*/

func GetHashMapKeyVals[T any](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
	parseVal func(string) (T, error),
) ([]uuid.UUID, []T, map[uuid.UUID]T, error) {
	rawMap, err := client.HGetAll(ctx, key).Result()
	if IsCacheMiss(err) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, NewError(err, resource)
	}
	if len(rawMap) == 0 {
		return nil, nil, nil, nil
	}

	keyIDs := make([]uuid.UUID, 0, len(rawMap))
	valMap := make(map[uuid.UUID]T, len(rawMap))

	seenVals := make(map[string]bool)
	valueList := make([]T, 0)

	for k, v := range rawMap {
		sessID, err := uuid.Parse(k)
		if err != nil {
			continue
		}

		if v == "" {
			continue
		}

		parsedVal, err := parseVal(v)
		if err != nil {
			continue
		}

		keyIDs = append(keyIDs, sessID)
		valMap[sessID] = parsedVal

		if !seenVals[v] {
			seenVals[v] = true
			valueList = append(valueList, parsedVal)
		}
	}

	if len(keyIDs) == 0 {
		return nil, nil, nil, nil
	}

	return keyIDs, valueList, valMap, nil
}

func SetHashMapKeyVals[K comparable, T any](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	key string,
	data map[K]*T,
	ttl time.Duration,
	keyFieldFn func(K) string,
	marshalFn func(*T) ([]byte, error),
) error {
	if len(data) == 0 {
		return nil
	}

	args := make([]any, 0, len(data)*2)
	for id, entity := range data {
		if entity == nil {
			continue
		}
		raw, err := marshalFn(entity)
		if err != nil {
			return ErrResourceMarshalFailed().
				Meta("resource", resource.String()).
				Meta("key", key).
				Wrap(err)
		}
		args = append(args, keyFieldFn(id), raw)
	}

	if len(args) == 0 {
		return nil
	}

	if ttl > 0 {
		pipe := client.Pipeline()
		pipe.HSet(ctx, key, args...)
		pipe.Expire(ctx, key, ttl)
		if _, err := pipe.Exec(ctx); err != nil {
			return NewError(err, resource)
		}
		return nil
	}

	if err := client.HSet(ctx, key, args...).Err(); err != nil {
		return NewError(err, resource)
	}

	return nil
}

// getBatchHashMaps fetches HGETALL for multiple keys in a single pipeline pass.
func getBatchHashMaps(
	ctx context.Context,
	resource Resource,
	client redisdriver.Cmdable,
	keys []string,
) ([]map[string]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}

	cmds := make([]*redisdriver.MapStringStringCmd, len(keys))
	_, err := client.Pipelined(ctx, func(pipe redisdriver.Pipeliner) error {
		for i, key := range keys {
			cmds[i] = pipe.HGetAll(ctx, key)
		}
		return nil
	})
	if err != nil && !errors.Is(err, redisdriver.Nil) {
		return nil, NewError(err, resource)
	}

	results := make([]map[string]string, len(keys))
	for i, cmd := range cmds {
		res, cmdErr := cmd.Result()
		if cmdErr != nil || len(res) == 0 {
			continue
		}
		results[i] = res
	}

	return results, nil
}

// GetBatchSetIDs fetches SMEMBERS for multiple set keys in chunks via pipelining,
// returning a map of identifier to parsed UUID members and any missing identifiers.
func GetBatchSetIDs[K comparable](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	keyFn func(K) string,
	identifiers []K,
) (map[K][]uuid.UUID, []K, error) {
	if len(identifiers) == 0 {
		return nil, nil, nil
	}

	found := make(map[K][]uuid.UUID, len(identifiers))
	missing := make([]K, 0, len(identifiers))

	for i := 0; i < len(identifiers); i += maxBatchSize {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}

		end := min(i+maxBatchSize, len(identifiers))
		idChunk := identifiers[i:end]

		cmds := make([]*redisdriver.StringSliceCmd, len(idChunk))
		_, err := client.Pipelined(ctx, func(pipe redisdriver.Pipeliner) error {
			for j, id := range idChunk {
				cmds[j] = pipe.SMembers(ctx, keyFn(id))
			}
			return nil
		})
		if err != nil && !errors.Is(err, redisdriver.Nil) {
			return nil, nil, NewError(err, resource)
		}

		for j, id := range idChunk {
			members, cmdErr := cmds[j].Result()
			if IsCacheMiss(cmdErr) || len(members) == 0 {
				missing = append(missing, id)
				continue
			}
			if cmdErr != nil {
				return nil, nil, NewError(cmdErr, resource)
			}

			ids := make([]uuid.UUID, 0, len(members))
			for _, m := range members {
				parsed, parseErr := uuid.Parse(m)
				if parseErr != nil {
					continue
				}
				ids = append(ids, parsed)
			}

			if len(ids) == 0 {
				missing = append(missing, id)
				continue
			}

			found[id] = ids
		}
	}

	return found, missing, nil
}

// SetBatchSetIDs replaces multiple Redis Set keys in chunks using a single pipeline per chunk.
func SetBatchSetIDs[K comparable](
	ctx context.Context,
	client redisdriver.Cmdable,
	resource Resource,
	keyFn func(K) string,
	data map[K][]uuid.UUID,
	ttl time.Duration,
) error {
	if len(data) == 0 {
		return nil
	}

	type setEntry struct {
		key     string
		members []any
	}

	entries := make([]setEntry, 0, len(data))
	for id, ids := range data {
		if len(ids) == 0 {
			continue
		}
		members := make([]any, len(ids))
		for i, uid := range ids {
			members[i] = uid.String()
		}
		entries = append(entries, setEntry{
			key:     keyFn(id),
			members: members,
		})
	}

	if len(entries) == 0 {
		return nil
	}

	for i := 0; i < len(entries); i += maxBatchSize {
		if err := ctx.Err(); err != nil {
			return err
		}

		end := min(i+maxBatchSize, len(entries))
		chunk := entries[i:end]

		pipe := client.Pipeline()
		for _, entry := range chunk {
			pipe.Del(ctx, entry.key)
			pipe.SAdd(ctx, entry.key, entry.members...)
			if ttl > 0 {
				pipe.Expire(ctx, entry.key, ttl)
			}
		}

		if _, err := pipe.Exec(ctx); err != nil {
			return NewError(err, resource)
		}
	}

	return nil
}
