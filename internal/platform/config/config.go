// Package config provides application configuration management.
package config

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/spf13/viper"
)

var (
	cfg *Config
	mu  sync.RWMutex
	// loadMu guards loadDone/loadErr: the first Load attempt's outcome is
	// remembered, so a failed first load surfaces its error on retry
	// instead of being swallowed by a sync.Once.
	loadMu   sync.Mutex
	loadDone bool
	loadErr  error
)

// Config represents the application configuration. The database
// connection, logging and metrics are configured by environment variables
// (DB_*, LOG_*, METRICS_*), not by this file.
type Config struct {
	App         AppConfig         `mapstructure:"app"`
	Server      ServerConfig      `mapstructure:"server"`
	Valkey      ValkeyConfig      `mapstructure:"valkey"`
	Auth        AuthConfig        `mapstructure:"auth"`
	Email       EmailConfig       `mapstructure:"email"`
	Storage     StorageConfig     `mapstructure:"storage"`
	Ticket      TicketConfig      `mapstructure:"ticket"`
	Features    FeaturesConfig    `mapstructure:"features"`
	Maintenance MaintenanceConfig `mapstructure:"maintenance"`
	Runner      RunnerConfig      `mapstructure:"runner"`
	Push        PushConfig        `mapstructure:"push"`
}

type PushConfig struct {
	Enabled         bool   `mapstructure:"enabled"`
	VAPIDPublicKey  string `mapstructure:"vapid_public_key"`
	VAPIDPrivateKey string `mapstructure:"vapid_private_key"`
	VAPIDContact    string `mapstructure:"vapid_contact"`
}

type AppConfig struct {
	Name     string `mapstructure:"name"`
	Version  string `mapstructure:"version"`
	Env      string `mapstructure:"env"`
	Debug    bool   `mapstructure:"debug"`
	Timezone string `mapstructure:"timezone"`
	DemoMode bool   `mapstructure:"demo_mode"`
}

type ServerConfig struct {
	Host            string        `mapstructure:"host"`
	Port            int           `mapstructure:"port"`
	ReadTimeout     time.Duration `mapstructure:"read_timeout"`
	WriteTimeout    time.Duration `mapstructure:"write_timeout"`
	ShutdownTimeout time.Duration `mapstructure:"shutdown_timeout"`
	CORS            CORSConfig    `mapstructure:"cors"`
	Swagger         SwaggerConfig `mapstructure:"swagger"`
}

// SwaggerConfig controls API documentation exposure.
type SwaggerConfig struct {
	Enabled bool `mapstructure:"enabled"` // Whether to serve Swagger UI at /swagger/
	Public  bool `mapstructure:"public"`  // If true, no auth required; if false, requires login
}

type CORSConfig struct {
	Enabled bool     `mapstructure:"enabled"`
	Origins []string `mapstructure:"origins"`
	Methods []string `mapstructure:"methods"`
	Headers []string `mapstructure:"headers"`
}

type ValkeyConfig struct {
	Host         string `mapstructure:"host"`
	Port         int    `mapstructure:"port"`
	Password     string `mapstructure:"password"`
	DB           int    `mapstructure:"db"`
	MaxRetries   int    `mapstructure:"max_retries"`
	PoolSize     int    `mapstructure:"pool_size"`
	MinIdleConns int    `mapstructure:"min_idle_conns"`
	Session      struct {
		Prefix string        `mapstructure:"prefix"`
		TTL    time.Duration `mapstructure:"ttl"`
	} `mapstructure:"session"`
	Cache struct {
		Prefix string        `mapstructure:"prefix"`
		TTL    time.Duration `mapstructure:"ttl"`
	} `mapstructure:"cache"`
}

type AuthConfig struct {
	JWT struct {
		Secret          string        `mapstructure:"secret"`
		Issuer          string        `mapstructure:"issuer"`
		Audience        string        `mapstructure:"audience"`
		AccessTokenTTL  time.Duration `mapstructure:"access_token_ttl"`
		RefreshTokenTTL time.Duration `mapstructure:"refresh_token_ttl"`
	} `mapstructure:"jwt"`
	Session struct {
		CookieName         string `mapstructure:"cookie_name"`
		Secure             bool   `mapstructure:"secure"`
		HTTPOnly           bool   `mapstructure:"http_only"`
		SameSite           string `mapstructure:"same_site"`
		MaxAge             int    `mapstructure:"max_age"`
		SessionMaxTime     int    `mapstructure:"SessionMaxTime"`
		SessionMaxIdleTime int    `mapstructure:"SessionMaxIdleTime"`
	} `mapstructure:"session"`
	Password struct {
		MinLength        int  `mapstructure:"min_length"`
		RequireUppercase bool `mapstructure:"require_uppercase"`
		RequireLowercase bool `mapstructure:"require_lowercase"`
		RequireNumber    bool `mapstructure:"require_number"`
		RequireSpecial   bool `mapstructure:"require_special"`
		BcryptCost       int  `mapstructure:"bcrypt_cost"`
	} `mapstructure:"password"`
}

type EmailConfig struct {
	Enabled  bool   `mapstructure:"enabled"`
	From     string `mapstructure:"from"`
	FromName string `mapstructure:"from_name"`
	SMTP     struct {
		Host       string `mapstructure:"host"`
		Port       int    `mapstructure:"port"`
		User       string `mapstructure:"user"`
		Password   string `mapstructure:"password"`
		AuthType   string `mapstructure:"auth_type"`
		TLS        bool   `mapstructure:"tls"`
		TLSMode    string `mapstructure:"tls_mode"`
		SkipVerify bool   `mapstructure:"skip_verify"`
	} `mapstructure:"smtp"`
	Templates struct {
		Path string `mapstructure:"path"`
	} `mapstructure:"templates"`
	Queue struct {
		Workers       int           `mapstructure:"workers"`
		BufferSize    int           `mapstructure:"buffer_size"`
		RetryAttempts int           `mapstructure:"retry_attempts"`
		RetryDelay    time.Duration `mapstructure:"retry_delay"`
	} `mapstructure:"queue"`
	Inbound EmailInboundConfig `mapstructure:"inbound"`
}

type EmailInboundConfig struct {
	Enabled        bool          `mapstructure:"enabled"`
	PollInterval   time.Duration `mapstructure:"poll_interval"`
	WorkerCount    int           `mapstructure:"worker_count"`
	MaxAccounts    int           `mapstructure:"max_accounts"`
	TrustedHeaders []string      `mapstructure:"trusted_headers"`
}

// StorageConfig configures article attachment storage (internal/storage).
type StorageConfig struct {
	// Type selects the article storage backend: "db" (ArticleStorageDB,
	// default) or "fs" (ArticleStorageFS). The STORAGE_TYPE environment
	// variable overrides it.
	Type  string `mapstructure:"type"`
	Local struct {
		// Path is the storage root (STORAGE_PATH overrides it); the fs
		// backend keeps articles in <Path>/var/article in the OTRS layout.
		Path string `mapstructure:"path"`
	} `mapstructure:"local"`
	Attachments struct {
		MaxSize      int64    `mapstructure:"max_size"`
		AllowedTypes []string `mapstructure:"allowed_types"`
	} `mapstructure:"attachments"`
}

type TicketConfig struct {
	IDPrefix        string `mapstructure:"id_prefix"`
	IDFormat        string `mapstructure:"id_format"`
	DefaultPriority string `mapstructure:"default_priority"`
	DefaultStatus   string `mapstructure:"default_status"`
	AutoAssign      bool   `mapstructure:"auto_assign"`
	Service         struct {
		DefaultUnknownCustomer bool `mapstructure:"default_unknown_customer"`
	} `mapstructure:"service"`
	SLA struct {
		Enabled       bool          `mapstructure:"enabled"`
		FirstResponse time.Duration `mapstructure:"first_response"`
		Resolution    time.Duration `mapstructure:"resolution"`
	} `mapstructure:"sla"`
	Notifications struct {
		CustomerCreate bool `mapstructure:"customer_create"`
		CustomerUpdate bool `mapstructure:"customer_update"`
		AgentAssign    bool `mapstructure:"agent_assign"`
		AgentMention   bool `mapstructure:"agent_mention"`
	} `mapstructure:"notifications"`
	Frontend struct {
		AgentTicketNote struct {
			RequiredTimeUnits bool `mapstructure:"required_time_units"`
		} `mapstructure:"agent_ticket_note"`
	} `mapstructure:"frontend"`
	BulkActions struct {
		MaxSelectAll int `mapstructure:"max_select_all"`
	} `mapstructure:"bulk_actions"`
}

// FeaturesConfig holds the feature switches GoatFlow reads.
type FeaturesConfig struct {
	Registration bool `mapstructure:"registration"`
	LostPassword bool `mapstructure:"lost_password"`
}

type MaintenanceConfig struct {
	Mode                      bool     `mapstructure:"mode"`
	Message                   string   `mapstructure:"message"`
	AllowedIPs                []string `mapstructure:"allowed_ips"`
	TimeNotifyUpcomingMinutes int      `mapstructure:"time_notify_upcoming_minutes"` // Minutes before maintenance to show notification
	DefaultNotifyMessage      string   `mapstructure:"default_notify_message"`       // Default notification message
	DefaultLoginMessage       string   `mapstructure:"default_login_message"`        // Default login page message
}

// RunnerConfig contains configuration for background task runner.
type RunnerConfig struct {
	SessionCleanup struct {
		Interval time.Duration `mapstructure:"interval"`
	} `mapstructure:"session_cleanup"`
}

// Load initializes the configuration with hot reload support. Only the first
// call performs the load; later calls return the first call's error (or nil
// on success) so a failed first load is never silently forgotten.
func Load(configPath string) error {
	loadMu.Lock()
	defer loadMu.Unlock()
	if loadDone {
		return loadErr
	}
	loadErr = func() error {
		var err error
		v := viper.New()

		// Set config type
		v.SetConfigType("yaml")

		// Load default configuration
		v.SetConfigName("default")
		v.AddConfigPath(configPath)
		if err = v.ReadInConfig(); err != nil {
			err = fmt.Errorf("failed to read default config: %w", err)
			return err
		}

		// Load environment-specific config (optional)
		v.SetConfigName("config")
		if err = v.MergeInConfig(); err != nil {
			// It's OK if config.yaml doesn't exist
			if _, ok := err.(viper.ConfigFileNotFoundError); !ok {
				err = fmt.Errorf("failed to merge config: %w", err)
				return err
			}
			err = nil
		}

		// Environment variable overrides
		v.SetEnvPrefix("GoatFlow")
		v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
		v.AutomaticEnv()

		// Unmarshal configuration
		cfg = &Config{}
		if err = v.Unmarshal(cfg); err != nil {
			err = fmt.Errorf("failed to unmarshal config: %w", err)
			return err
		}
		cfg.App.Env = AppEnv(cfg)

		// Watch for config changes
		v.WatchConfig()
		v.OnConfigChange(func(e fsnotify.Event) {
			fmt.Printf("Config file changed: %s\n", e.Name)
			mu.Lock()
			defer mu.Unlock()

			// Create new config instance
			newCfg := &Config{}
			if err := v.Unmarshal(newCfg); err != nil {
				fmt.Printf("Failed to reload config: %v\n", err)
				return
			}
			newCfg.App.Env = AppEnv(newCfg)

			// Atomic swap
			cfg = newCfg
			fmt.Println("Configuration reloaded successfully")
		})
		return err
	}()
	loadDone = true
	return loadErr
}

// Get returns the current configuration (thread-safe). Before any successful
// load it returns a non-nil empty configuration so callers can dereference
// it without a nil check.
func Get() *Config {
	mu.RLock()
	defer mu.RUnlock()
	if cfg == nil {
		return &Config{}
	}
	return cfg
}

// GetValkeyAddr returns the Valkey server address.
func (c *ValkeyConfig) GetValkeyAddr() string {
	return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

// GetServerAddr returns the server listen address.
func (c *ServerConfig) GetServerAddr() string {
	return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

// IsProduction returns true if running in production mode.
func (c *AppConfig) IsProduction() bool {
	return c.Env == EnvProduction
}

// IsDevelopment returns true if running in development mode.
func (c *AppConfig) IsDevelopment() bool {
	return c.Env == EnvDevelopment
}

// Deployment environment names returned by AppEnv.
const (
	EnvProduction  = "production"
	EnvDevelopment = "development"
)

// AppEnv is the single source of the deployment environment. The APP_ENV
// environment variable wins over app.env from the config files (whose shipped
// default is "development"), so APP_ENV=production can never be downgraded by
// config. "prod" is an alias for "production". Empty means development.
func AppEnv(c *Config) string {
	env := os.Getenv("APP_ENV")
	if env == "" && c != nil {
		env = c.App.Env
	}
	env = strings.ToLower(strings.TrimSpace(env))
	switch env {
	case "", "dev":
		return EnvDevelopment
	case "prod":
		return EnvProduction
	}
	return env
}

// IsProductionEnv reports whether AppEnv(c) is production.
func IsProductionEnv(c *Config) bool {
	return AppEnv(c) == EnvProduction
}

// JWTPlaceholderSecret is a well-known value that must never sign tokens.
// Older config/default.yaml files shipped it as auth.jwt.secret.
const JWTPlaceholderSecret = "development-placeholder-not-for-production"

// JWTSecret resolves the token signing secret: JWT_SECRET, then auth.jwt.secret
// (settable via GOATFLOW_AUTH_JWT_SECRET or config.yaml). Known placeholder
// values resolve to "" so callers treat them as unset.
func JWTSecret(c *Config) string {
	secret := strings.TrimSpace(os.Getenv("JWT_SECRET"))
	if secret == "" && c != nil {
		secret = strings.TrimSpace(c.Auth.JWT.Secret)
	}
	if isPlaceholderJWTSecret(secret) {
		return ""
	}
	return secret
}

func isPlaceholderJWTSecret(s string) bool {
	return s == JWTPlaceholderSecret || s == "CHANGE_THIS_SECRET_KEY_BEFORE_USE"
}

// LoadFromFile loads configuration from a specific file (useful for testing).
func LoadFromFile(configFile string) error {
	v := viper.New()
	v.SetConfigFile(configFile)
	v.SetConfigType("yaml")

	if err := v.ReadInConfig(); err != nil {
		return fmt.Errorf("failed to read config file: %w", err)
	}

	mu.Lock()
	defer mu.Unlock()

	cfg = &Config{}
	if err := v.Unmarshal(cfg); err != nil {
		return fmt.Errorf("failed to unmarshal config: %w", err)
	}
	cfg.App.Env = AppEnv(cfg)

	loadMu.Lock()
	loadDone, loadErr = true, nil
	loadMu.Unlock()
	return nil
}

// MustLoad loads configuration and panics on error.
func MustLoad(configPath string) {
	if err := Load(configPath); err != nil {
		panic(fmt.Sprintf("Failed to load configuration: %v", err))
	}
}
