package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"
)

type Config struct {
	// Server & Environment
	AppName            string        `env:"APP_NAME" envDefault:"bonfire-api"`
	AppEnv             string        `env:"APP_ENV" envDefault:"development"`
	Domain             string        `env:"DOMAIN" envDefault:"api.bonfire"`
	Port               string        `env:"PORT" envDefault:"8080"`
	FrontendURL        string        `env:"FRONTEND_URL,required"`
	TrustProxy         bool          `env:"TRUST_PROXY" envDefault:"false"`
	RequestTimeout     time.Duration `env:"HTTP_REQUEST_TIMEOUT" envDefault:"10s"`
	ServerReadTimeout  time.Duration `env:"HTTP_READ_TIMEOUT" envDefault:"5s"`
	ServerWriteTimeout time.Duration `env:"HTTP_WRITE_TIMEOUT" envDefault:"20s"`
	ShutdownTimeout    time.Duration `env:"HTTP_SHUTDOWN_TIMEOUT" envDefault:"10s"`

	// Database (PostgreSQL / Pgx)
	DatabaseURL       string        `env:"DATABASE_URL,required"`
	DBHealthCheck     time.Duration `env:"DB_HEALTH_CHECK" envDefault:"1m"`
	DBMaxConnIdleTime time.Duration `env:"DB_MAX_CONN_IDLE_TIME" envDefault:"30m"`
	DBMaxConnLifetime time.Duration `env:"DB_MAX_CONN_LIFETIME" envDefault:"1h"`
	DBMaxConns        int           `env:"DB_MAX_CONNS" envDefault:"25"`
	DBMinConns        int           `env:"DB_MIN_CONNS" envDefault:"5"`

	// Cache & State (Redis)
	RedisURL             string        `env:"REDIS_URL,required"`
	RedisPoolSize        int           `env:"REDIS_POOL_SIZE" envDefault:"50"`
	RedisMinIdleConns    int           `env:"REDIS_MIN_IDLE_CONNS" envDefault:"10"`
	RedisConnMaxIdleTime time.Duration `env:"REDIS_CONN_MAX_IDLE_TIME" envDefault:"30m"`
	RedisConnMaxLifetime time.Duration `env:"REDIS_CONN_MAX_LIFETIME" envDefault:"1h"`

	// Security & Auth
	JWTAccessSecret        string `env:"JWT_ACCESS_SECRET,required"`
	JWTRefreshSecret       string `env:"JWT_REFRESH_SECRET,required"`
	JWTEmailVerifySecret   string `env:"JWT_EMAIL_VERIFY_SECRET,required"`
	JWTPasswordResetSecret string `env:"JWT_PASSWORD_RESET_SECRET,required"`

	JWTAccessTTL        time.Duration `env:"JWT_ACCESS_TTL" envDefault:"15m"`
	JWTRefreshTTL       time.Duration `env:"JWT_REFRESH_TTL" envDefault:"168h"`
	JWTEmailVerifyTTL   time.Duration `env:"JWT_EMAIL_VERIFY_TTL" envDefault:"24h"`
	JWTPasswordResetTTL time.Duration `env:"JWT_PASSWORD_RESET_TTL" envDefault:"15m"`

	AuthRateLimit         int           `env:"AUTH_RATE_LIMIT" envDefault:"20"`
	AuthRateWindow        time.Duration `env:"AUTH_RATE_WINDOW" envDefault:"1m"`
	PublicRateLimit       int           `env:"AUTH_RATE_LIMIT" envDefault:"20"`
	PublicRateLimitWindow time.Duration `env:"AUTH_RATE_WINDOW" envDefault:"1m"`

	CORSAllowedOrigins []string `env:"CORS_ALLOWED_ORIGINS" envDefault:"http://localhost:5173" envSeparator:","`

	// Transactional Outbox Pattern
	OutboxPollInterval        time.Duration `env:"OUTBOX_POLL_INTERVAL" envDefault:"5s"`
	OutboxLeaseDuration       time.Duration `env:"OUTBOX_LEASE_DURATION" envDefault:"30s"`
	OutboxSweepInterval       time.Duration `env:"OUTBOX_SWEEP_INTERVAL" envDefault:"30s"`
	OutboxHandlerTimeout      time.Duration `env:"OUTBOX_HANDLER_TIMEOUT" envDefault:"15s"`
	OutboxMaxWorkers          int           `env:"OUTBOX_MAX_WORKERS" envDefault:"4"`
	OutboxJanitorInterval     time.Duration `env:"OUTBOX_JANITOR_INTERVAL" envDefault:"1m"`
	OutboxProcessedRetention  time.Duration `env:"OUTBOX_PROCESSED_RETENTION" envDefault:"24h"`
	OutboxDeadLetterRetention time.Duration `env:"OUTBOX_DEAD_LETTER_RETENTION" envDefault:"720h"`
	OutboxJanitorBatchSize    int           `env:"OUTBOX_JANITOR_BATCH_SIZE" envDefault:"500"`
	OutboxStaleThreshold      time.Duration `env:"OUTBOX_STALE_THRESHOLD" envDefault:"5m"`

	// Email Service
	ResendApiKey     string `env:"RESEND_API_KEY"`
	EmailFromAddress string `env:"EMAIL_FROM_ADDRESS"`
	EmailOverrideTo  string `env:"EMAIL_OVERRIDE_TO"`
}

func (c *Config) IsDevelopment() bool {
	return c.AppEnv == "development"
}

func (c *Config) IsStaging() bool {
	return c.AppEnv == "staging"
}

func (c *Config) IsProduction() bool {
	return c.AppEnv == "production"
}

func Load() (*Config, error) {
	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to load .env file: %w", err)
	}

	var cfg Config

	if err := env.Parse(&cfg); err != nil {
		return nil, fmt.Errorf("configuration parsing error: %w", err)
	}

	cfg.normalizePort()
	cfg.normalizeEnv()

	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("configuration validation error: %w", err)
	}

	return &cfg, nil
}

func (c *Config) validate() error {
	if c.ResendApiKey != "" {
		if c.EmailFromAddress == "" {
			return errors.New("EMAIL_FROM_ADDRESS is required when RESEND_API_KEY is provided")
		}
	}
	return nil
}

func (c *Config) normalizePort() {
	c.Port = strings.TrimSpace(c.Port)
	if c.Port != "" && !strings.HasPrefix(c.Port, ":") {
		c.Port = ":" + c.Port
	}
}

func (c *Config) normalizeEnv() {
	c.AppEnv = strings.ToLower(strings.TrimSpace(c.AppEnv))
	if c.AppEnv == "" {
		c.AppEnv = "development"
	}
}
