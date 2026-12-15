package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"bonfire-api/internal/auth"
	"bonfire-api/internal/bootstrap"
	"bonfire-api/internal/channel"
	"bonfire-api/internal/config"
	"bonfire-api/internal/db"
	"bonfire-api/internal/email"
	"bonfire-api/internal/gateway"
	"bonfire-api/internal/health"
	"bonfire-api/internal/httpio"
	"bonfire-api/internal/outbox"
	"bonfire-api/internal/pkg/logger"
	"bonfire-api/internal/pkg/validator"
	"bonfire-api/internal/redisx"
	"bonfire-api/internal/relation"
	"bonfire-api/internal/shield"
	"bonfire-api/internal/token"
	"bonfire-api/internal/user"

	"github.com/go-redis/redis_rate/v10"
)


func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load config", slog.Any("error", err))
		os.Exit(1)
	}

	logger.Init(logger.Config{
		Level:     slog.LevelInfo,
		AddSource: cfg.IsDevelopment(),
	})

	if err := run(cfg); err != nil {
		slog.Error("startup failed", slog.Any("error", err))
		os.Exit(1)
	}
}

func run(cfg *config.Config) error {
	ctx, stop := signal.NotifyContext(
		context.Background(),
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGQUIT,
	)
	defer stop()

	dbClient, err := db.NewPool(ctx, db.PoolConfig{
		ConnString:      cfg.DatabaseURL,
		MaxConns:        cfg.DBMaxConns,
		MinConns:        cfg.DBMinConns,
		MaxConnLifetime: cfg.DBMaxConnLifetime,
		MaxConnIdleTime: cfg.DBMaxConnIdleTime,
		HealthCheck:     cfg.DBHealthCheck,
	})
	if err != nil {
		return err
	}
	defer dbClient.Close()

	cacheClient, err := redis.NewConn(ctx, redis.ConnConfig{
		ConnString:      cfg.RedisURL,
		PoolSize:        cfg.RedisPoolSize,
		MinIdleConns:    cfg.RedisMinIdleConns,
		ConnMaxIdleTime: cfg.RedisConnMaxIdleTime,
		ConnMaxLifetime: cfg.RedisConnMaxLifetime,
	})
	if err != nil {
		return err
	}
	defer cacheClient.Close()

	tokenProvider, err := token.NewProvider(token.ProviderConfig{
		Issuer: cfg.AppName,
		Access: token.TypeConfig{
			Secret: cfg.JWTAccessSecret,
			TTL:    cfg.JWTAccessTTL,
		},
		Refresh: token.TypeConfig{
			Secret: cfg.JWTRefreshSecret,
			TTL:    cfg.JWTRefreshTTL,
		},
		EmailVerify: token.TypeConfig{
			Secret: cfg.JWTEmailVerifySecret,
			TTL:    cfg.JWTEmailVerifyTTL,
		},
		PasswordReset: token.TypeConfig{
			Secret: cfg.JWTPasswordResetSecret,
			TTL:    cfg.JWTPasswordResetTTL,
		},
	})
	if err != nil {
		return err
	}
	dbStore := db.NewStore(dbClient)
	rateLimiter := redis_rate.NewLimiter(cacheClient)

	val := validator.New()
	val.RegisterAliases(user.ValidationAliases())
	bind := httpio.NewBind(val)

	mailer := email.NewMailer(email.Config{
		ResendAPIKey: cfg.ResendApiKey,
		FromAddress:  cfg.EmailFromAddress,
		FrontendURL:  cfg.FrontendURL,
		OverrideTo:   cfg.EmailOverrideTo,
	})

	authCache := auth.NewCache(cacheClient)
	bootstrapCache := bootstrap.NewCache(cacheClient)
	memberCache := channel.NewMemberCache(cacheClient)
	sessionCache := auth.NewSessionCache(cacheClient)
	shieldCache := shield.NewCache(cacheClient)
	tokenCache := token.NewCache(cacheClient)
	relationCache := relation.NewCache(cacheClient)
	userCache := user.NewCache(cacheClient)

	channelRepo := channel.NewChannelRepository(dbStore)
	memberRepo := channel.NewMemberRepository(dbStore)
	outboxRepo := outbox.NewRepository(dbStore)
	sessionRepo := auth.NewSessionRepository(dbStore)
	relationRepo := relation.NewRepository(dbStore)
	userRepo := user.NewRepository(dbStore)

	cachedMemberRepo := channel.NewCachedMemberRepository(memberCache, memberRepo)
	cachedRelationRepo := relation.NewCachedRepository(relationCache, relationRepo)
	cachedUserRepo := user.NewCachedRepository(userCache, userRepo)

	gatewayCache := gateway.NewCache(cacheClient)
	pubsub := redis.NewPubSub(cacheClient)
	broadcaster := gateway.NewBroadcaster(gatewayCache, pubsub)

	authSvc := auth.NewService(
		authCache,
		sessionCache,
		sessionRepo,
		broadcaster,
		outboxRepo,
		shieldCache,
		tokenCache,
		tokenProvider,
		userCache,
		userRepo,
		cachedUserRepo,
		dbStore,
	)
	bootstrapSvc := bootstrap.NewService(
		bootstrapCache,
		channelRepo,
		memberRepo,
		relationRepo,
		userRepo,
	)
	gatewaySvc := gateway.NewService(
		gatewayCache,
		broadcaster,
		pubsub,
		relationCache,
	)
	memberSvc := channel.NewMemberService(
		memberCache,
		memberRepo,
		cachedMemberRepo,
		broadcaster,
	)
	relationSvc := relation.NewService(
		relationCache,
		relationRepo,
		broadcaster,
		gatewayCache,
		channelRepo,
		memberRepo,
		userRepo,
		cachedUserRepo,
		dbStore,
	)
	userSvc := user.NewService(
		userCache,
		userRepo,
		cachedUserRepo,
		cachedRelationRepo,
		authCache,
		broadcaster,
		outboxRepo,
		sessionCache,
		sessionRepo,
		dbStore,
	)

	authHandler := auth.NewHandler(authSvc, bind)
	bootstrapHandler := bootstrap.NewHandler(bootstrapSvc, bind)
	healthHandler := health.NewHandler(cacheClient, dbClient)
	memberHandler := channel.NewMemberHandler(memberSvc, bind)
	relationHandler := relation.NewHandler(relationSvc, bind)
	userHandler := user.NewHandler(userSvc, bind)

	wsHub := gateway.NewHub(gatewaySvc)
	gateway.RegisterEvents(wsHub, broadcaster, relationCache)
	go wsHub.Run(ctx)

	gatewayHandler := gateway.NewHandler(wsHub, gatewaySvc, bind)

	panicPolicy, err := outbox.ParsePanicPolicy(cfg.OutboxPanicPolicy)
	if err != nil {
		return err
	}

	outboxWorker := outbox.NewWorker(outboxRepo, outbox.Config{
		PollInterval:   cfg.OutboxPollInterval,
		LeaseDuration:  cfg.OutboxLeaseDuration,
		HandlerTimeout: cfg.OutboxHandlerTimeout, // NEW
		MaxWorkers:     cfg.OutboxMaxWorkers,
		PanicPolicy:    panicPolicy, // NEW
	})

	auth.RegisterEvents(outboxWorker, mailer, broadcaster)

	outboxJanitor := outbox.NewJanitor(outboxRepo, outbox.JanitorConfig{
		Interval:            cfg.OutboxJanitorInterval, // NEW (all five)
		ProcessedRetention:  cfg.OutboxProcessedRetention,
		DeadLetterRetention: cfg.OutboxDeadLetterRetention,
		BatchSize:           cfg.OutboxJanitorBatchSize,
		StaleThreshold:      cfg.OutboxStaleThreshold,
	})

	outboxWorker.Start(ctx)
	outboxJanitor.Start(ctx)

	// Deferred after the database and cache Close calls, so it runs before them.
	defer func() {
		// ctx is already canceled by the shutdown signal, so use a fresh one.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), outboxWorker.DrainTimeout()+5*time.Second)
		defer cancel()

		outboxWorker.Stop(shutdownCtx)
		outboxJanitor.Stop(shutdownCtx)
	}()

	app := &Application{
		Config:      cfg,
		RateLimiter: rateLimiter,
		Tokens:      tokenProvider,
		Handlers: Handlers{
			Auth:      authHandler,
			Bootstrap: bootstrapHandler,
			Gateway:   gatewayHandler,
			Health:    healthHandler,
			Member:    memberHandler,
			Relation:  relationHandler,
			User:      userHandler,
		},
	}

	return app.Serve(ctx)
}
