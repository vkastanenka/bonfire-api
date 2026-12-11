package user

// const publicCacheTTL = 24 * time.Hour

// // Versioned so a schema change can't break deserialization of old entries.
// // The {id} hash tag keeps all of a user's keys in one cluster slot.
// func publicCacheKey(id uuid.UUID) string { return "user:v1:{" + id.String() + "}:public" }

// // publicEntry mirrors Public field for field, so the two convert directly.
// // A field added to one but not the other fails to compile.
// type publicEntry struct {
// 	ID          uuid.UUID `json:"id"`
// 	Username    string    `json:"username"`
// 	DisplayName string    `json:"display_name"`
// 	Bio         *string   `json:"bio,omitempty"`
// 	BannerColor *string   `json:"banner_color,omitempty"`
// 	IsDisabled  bool      `json:"is_disabled"`
// 	UpdatedAt   time.Time `json:"updated_at"`
// }

// type publicLister interface {
// 	ListPublicByIDs(ctx context.Context, ids []uuid.UUID) ([]*Public, error)
// }

// type CachedRepository struct {
// 	next publicLister
// 	rdb  redis.Cmdable
// 	log  *slog.Logger
// }

// func (c *CachedRepository) ListPublicByIDs(ctx context.Context, ids []uuid.UUID) ([]*Public, error) {
// 	out := make([]*Public, 0, len(ids))
// 	var misses []uuid.UUID

// 	cmds, err := c.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
// 		for _, id := range ids {
// 			p.Get(ctx, publicCacheKey(id))
// 		}
// 		return nil
// 	})
// 	if err != nil && !errors.Is(err, redis.Nil) {
// 		c.log.WarnContext(ctx, "user cache read failed", "err", err)
// 		return c.next.ListPublicByIDs(ctx, ids) // the cache is best-effort
// 	}

// 	for i, id := range ids {
// 		b, err := cmds[i].(*redis.StringCmd).Bytes()
// 		var e publicEntry
// 		if err != nil || json.Unmarshal(b, &e) != nil {
// 			misses = append(misses, id)
// 			continue
// 		}
// 		p := Public(e)
// 		out = append(out, &p)
// 	}
// 	if len(misses) == 0 {
// 		return out, nil
// 	}

// 	fetched, err := c.next.ListPublicByIDs(ctx, misses)
// 	if err != nil {
// 		return nil, err
// 	}
// 	out = append(out, fetched...)

// 	if _, err := c.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
// 		for _, u := range fetched {
// 			if b, err := json.Marshal(publicEntry(*u)); err == nil {
// 				p.Set(ctx, publicCacheKey(u.ID), b, publicCacheTTL)
// 			}
// 		}
// 		return nil
// 	}); err != nil {
// 		c.log.WarnContext(ctx, "user cache write failed", "err", err)
// 	}
// 	return out, nil
// }

// const (
// 	CacheTTL = 24 * time.Hour
// )

// func CacheKey(id uuid.UUID) string { return "user:" + "{" + id.String() + "}" }

// type Cache struct {
// 	client redisdriver.Cmdable
// }

// func NewCache(client redisdriver.Cmdable) *Cache {
// 	return &Cache{client: client}
// }

// func (c *Cache) Get(ctx context.Context, id uuid.UUID) (*User, error) {
// 	return redis.GetAndUnmarshal(
// 		ctx,
// 		c.client,
// 		redis.ResourceUser,
// 		CacheKey(id),
// 		UnmarshalCacheDTO,
// 	)
// }

// func (c *Cache) Set(ctx context.Context, u *User) error {
// 	if u == nil {
// 		return nil
// 	}

// 	return redis.MarshalAndSet(
// 		ctx,
// 		c.client,
// 		redis.ResourceUser,
// 		CacheKey(u.ID),
// 		u,
// 		CacheTTL,
// 		MarshalCacheDTO,
// 	)
// }

// func (c *Cache) Delete(ctx context.Context, id uuid.UUID) error {
// 	if err := c.client.Del(ctx, CacheKey(id)).Err(); err != nil {
// 		return redis.NewError(err, redis.ResourceUser)
// 	}
// 	return nil
// }

// func (c *Cache) GetBatch(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*User, []uuid.UUID, error) {
// 	return redis.GetAndUnmarshalBatch(
// 		ctx,
// 		c.client,
// 		redis.ResourceUser,
// 		CacheKey,
// 		ids,
// 		UnmarshalCacheDTO,
// 	)
// }

// func (c *Cache) SetBatch(ctx context.Context, users map[uuid.UUID]*User) error {
// 	return redis.MarshalAndSetBatch(
// 		ctx,
// 		c.client,
// 		redis.ResourceUser,
// 		CacheKey,
// 		users,
// 		CacheTTL,
// 		MarshalCacheDTO,
// 	)
// }

// func (c *Cache) DeleteBatch(ctx context.Context, ids []uuid.UUID) error {
// 	return redis.DeleteBatch(ctx, c.client, redis.ResourceUser, CacheKey, ids)
// }

// type CacheDTO struct {
// 	ID                     uuid.UUID         `json:"id"`
// 	Email                  string            `json:"email"`
// 	Username               string            `json:"username"`
// 	DisplayName            string            `json:"display_name"`
// 	Bio                    *string           `json:"bio,omitempty"`
// 	BannerColor            *string           `json:"banner_color,omitempty"`
// 	PreferredPresence      *gateway.Presence `json:"preferred_presence,omitempty"`
// 	PreferredPresenceUntil *time.Time        `json:"preferred_presence_until,omitempty"`
// 	VerifiedAt             *time.Time        `json:"verified_at,omitempty"`
// 	DisabledAt             *time.Time        `json:"disabled_at,omitempty"`
// 	DeleteScheduledAt      *time.Time        `json:"delete_scheduled_at,omitempty"`
// 	DeletedAt              *time.Time        `json:"deleted_at,omitempty"`
// 	UpdatedAt              time.Time         `json:"updated_at"`
// }

// func NewCacheDTO(u *User) *CacheDTO {
// 	if u == nil {
// 		return nil
// 	}
// 	return &CacheDTO{
// 		ID:                     u.ID,
// 		Email:                  u.Email,
// 		Username:               u.Username,
// 		DisplayName:            u.DisplayName,
// 		Bio:                    u.Bio,
// 		BannerColor:            u.BannerColor,
// 		PreferredPresence:      u.PreferredPresence,
// 		PreferredPresenceUntil: u.PreferredPresenceUntil,
// 		VerifiedAt:             u.VerifiedAt,
// 		DisabledAt:             u.DisabledAt,
// 		DeleteScheduledAt:      u.DeleteScheduledAt,
// 		DeletedAt:             u.DeletedAt,
// 		UpdatedAt:              u.UpdatedAt,
// 	}
// }

// func (dto CacheDTO) ToDomain() *User {
// 	return Reconstitute(
// 		dto.ID,
// 		dto.Email,
// 		dto.Username,
// 		dto.DisplayName,
// 		"",
// 		dto.Bio,
// 		dto.BannerColor,
// 		dto.PreferredPresence,
// 		dto.PreferredPresenceUntil,
// 		dto.VerifiedAt,
// 		dto.DisabledAt,
// 		dto.DeleteScheduledAt,
// 		dto.DeletedAt,
// 		dto.UpdatedAt,
// 	)
// }

// func UnmarshalCacheDTO(data []byte) (*User, error) {
// 	var dto CacheDTO
// 	if err := json.Unmarshal(data, &dto); err != nil {
// 		return nil, err
// 	}
// 	return dto.ToDomain(), nil
// }

// func MarshalCacheDTO(u *User) ([]byte, error) {
// 	dto := NewCacheDTO(u)
// 	if dto == nil {
// 		return nil, nil
// 	}
// 	return json.Marshal(dto)
// }
