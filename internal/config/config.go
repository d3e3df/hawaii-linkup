package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"time"
)

type Config struct {
	AppAddress                   string
	ProfileBaseURL               string
	DatabaseURL                  string
	DatabaseMaxConns             int32
	DatabaseConnectTimeout       time.Duration
	MigrationTimeout             time.Duration
	CommandTimeout               time.Duration
	ProfileClientTimeout         time.Duration
	ProfileDialTimeout           time.Duration
	ProfileResponseHeaderTimeout time.Duration
	ProfileMaxResponseBytes      int64
	ReadHeaderTimeout            time.Duration
	WriteTimeout                 time.Duration
	IdleTimeout                  time.Duration
	MaxHeaderBytes               int
	ShutdownTimeout              time.Duration
	RankingAddress               string
	RankingTimeout               time.Duration
	RequestTimeout               time.Duration
	FeatureWorkers               int
	MaxActive                    int
	MaxQueued                    int
	ProbeInterval                time.Duration
	ProbeTimeout                 time.Duration
	ProbeTTL                     time.Duration
	ReadySuccesses               int
	Debug                        bool
}

func Default() Config {
	return Config{
		AppAddress:                   "127.0.0.1:8080",
		ProfileBaseURL:               "http://127.0.0.1:8081",
		DatabaseURL:                  "postgres://linkup:linkup@127.0.0.1:5432/linkup?sslmode=disable",
		DatabaseMaxConns:             10,
		DatabaseConnectTimeout:       5 * time.Second,
		MigrationTimeout:             30 * time.Second,
		CommandTimeout:               300 * time.Millisecond,
		ProfileClientTimeout:         time.Second,
		ProfileDialTimeout:           500 * time.Millisecond,
		ProfileResponseHeaderTimeout: 500 * time.Millisecond,
		ProfileMaxResponseBytes:      16384,
		ReadHeaderTimeout:            5 * time.Second,
		WriteTimeout:                 3 * time.Second,
		IdleTimeout:                  60 * time.Second,
		MaxHeaderBytes:               1 << 20,
		ShutdownTimeout:              5 * time.Second,
		RankingAddress:               "127.0.0.1:9090",
		RankingTimeout:               500 * time.Millisecond,
		RequestTimeout:               2 * time.Second,
		FeatureWorkers:               2,
		MaxActive:                    4,
		MaxQueued:                    8,
		ProbeInterval:                200 * time.Millisecond,
		ProbeTimeout:                 200 * time.Millisecond,
		ProbeTTL:                     time.Second,
		ReadySuccesses:               2,
	}
}

func Load() (Config, error) {
	if raw, present := os.LookupEnv("DATABASE_URL"); present && raw == "" {
		return Config{}, errors.New("DATABASE_URL is empty")
	}
	return load(os.Getenv)
}

func load(getenv func(string) string) (Config, error) {
	config := Default()
	config.AppAddress = valueOrDefault(getenv("LINKUP_ADDR"), config.AppAddress)
	config.ProfileBaseURL = valueOrDefault(getenv("PROFILE_BASE_URL"), config.ProfileBaseURL)
	config.DatabaseURL = valueOrDefault(getenv("DATABASE_URL"), config.DatabaseURL)
	config.RankingAddress = valueOrDefault(getenv("LINKUP_RANKING_ADDR"), config.RankingAddress)
	if err := config.loadLimits(getenv); err != nil {
		return Config{}, err
	}
	switch getenv("LINKUP_LOG_LEVEL") {
	case "debug":
		config.Debug = true
	case "info", "":
	default:
		return Config{}, errors.New("LINKUP_LOG_LEVEL must be info or debug")
	}

	durations := []struct {
		name   string
		target *time.Duration
	}{
		{"LINKUP_DB_CONNECT_TIMEOUT", &config.DatabaseConnectTimeout},
		{"LINKUP_MIGRATION_TIMEOUT", &config.MigrationTimeout},
		{"LINKUP_COMMAND_TIMEOUT", &config.CommandTimeout},
		{"PROFILE_CLIENT_TIMEOUT", &config.ProfileClientTimeout},
		{"PROFILE_DIAL_TIMEOUT", &config.ProfileDialTimeout},
		{"PROFILE_RESPONSE_HEADER_TIMEOUT", &config.ProfileResponseHeaderTimeout},
		{"LINKUP_READ_HEADER_TIMEOUT", &config.ReadHeaderTimeout},
		{"LINKUP_WRITE_TIMEOUT", &config.WriteTimeout},
		{"LINKUP_IDLE_TIMEOUT", &config.IdleTimeout},
		{"LINKUP_SHUTDOWN_TIMEOUT", &config.ShutdownTimeout},
		{"LINKUP_RANKING_TIMEOUT", &config.RankingTimeout},
		{"LINKUP_REQUEST_TIMEOUT", &config.RequestTimeout},
		{"LINKUP_DB_PROBE_INTERVAL", &config.ProbeInterval},
		{"LINKUP_DB_PROBE_TIMEOUT", &config.ProbeTimeout},
		{"LINKUP_DB_PROBE_TTL", &config.ProbeTTL},
	}
	for _, setting := range durations {
		if err := applyDuration(getenv(setting.name), setting.name, setting.target); err != nil {
			return Config{}, err
		}
	}
	if err := applyPositiveInt64(getenv("PROFILE_MAX_RESPONSE_BYTES"), "PROFILE_MAX_RESPONSE_BYTES", &config.ProfileMaxResponseBytes); err != nil {
		return Config{}, err
	}
	if raw := getenv("LINKUP_DB_MAX_CONNS"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || value <= 0 {
			return Config{}, fmt.Errorf("LINKUP_DB_MAX_CONNS must be a positive 32-bit integer, got %q", raw)
		}
		config.DatabaseMaxConns = int32(value)
	}
	if raw := getenv("LINKUP_MAX_HEADER_BYTES"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			return Config{}, fmt.Errorf("LINKUP_MAX_HEADER_BYTES must be a positive integer, got %q", raw)
		}
		config.MaxHeaderBytes = value
	}
	if err := config.Validate(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func (c *Config) loadLimits(getenv func(string) string) error {
	limits := []struct {
		name    string
		minimum int
		maximum int
		target  *int
	}{
		{"LINKUP_FEATURE_WORKERS", 1, 100, &c.FeatureWorkers},
		{"LINKUP_MAX_ACTIVE", 1, 1024, &c.MaxActive},
		{"LINKUP_MAX_QUEUED", 0, 1024, &c.MaxQueued},
		{"LINKUP_DB_READY_SUCCESSES", 1, 20, &c.ReadySuccesses},
	}
	for _, limit := range limits {
		if err := applyIntRange(getenv(limit.name), limit.name, limit.minimum, limit.maximum, limit.target); err != nil {
			return err
		}
	}
	return nil
}

func applyIntRange(raw, name string, minimum, maximum int, target *int) error {
	if raw == "" {
		return nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		return fmt.Errorf("%s must be between %d and %d", name, minimum, maximum)
	}
	*target = value
	return nil
}

func applyDuration(raw, name string, target *time.Duration) error {
	if raw == "" {
		return nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return fmt.Errorf("%s must be a positive duration, got %q", name, raw)
	}
	*target = value
	return nil
}

func applyPositiveInt64(raw, name string, target *int64) error {
	if raw == "" {
		return nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		return fmt.Errorf("%s must be a positive integer, got %q", name, raw)
	}
	*target = value
	return nil
}

func (c Config) Validate() error {
	if _, _, err := net.SplitHostPort(c.AppAddress); err != nil {
		return fmt.Errorf("LINKUP_ADDR must be host:port: %w", err)
	}
	parsed, err := url.Parse(c.ProfileBaseURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
		return errors.New("PROFILE_BASE_URL must be an absolute http(s) URL without credentials")
	}
	if err := validateDatabaseURL(c.DatabaseURL); err != nil {
		return err
	}
	durations := []struct {
		name  string
		value time.Duration
	}{
		{"LINKUP_DB_CONNECT_TIMEOUT", c.DatabaseConnectTimeout},
		{"LINKUP_MIGRATION_TIMEOUT", c.MigrationTimeout},
		{"LINKUP_COMMAND_TIMEOUT", c.CommandTimeout},
		{"PROFILE_CLIENT_TIMEOUT", c.ProfileClientTimeout},
		{"PROFILE_DIAL_TIMEOUT", c.ProfileDialTimeout},
		{"PROFILE_RESPONSE_HEADER_TIMEOUT", c.ProfileResponseHeaderTimeout},
		{"LINKUP_READ_HEADER_TIMEOUT", c.ReadHeaderTimeout},
		{"LINKUP_WRITE_TIMEOUT", c.WriteTimeout},
		{"LINKUP_IDLE_TIMEOUT", c.IdleTimeout},
		{"LINKUP_SHUTDOWN_TIMEOUT", c.ShutdownTimeout},
		{"LINKUP_RANKING_TIMEOUT", c.RankingTimeout},
		{"LINKUP_REQUEST_TIMEOUT", c.RequestTimeout},
		{"LINKUP_DB_PROBE_INTERVAL", c.ProbeInterval},
		{"LINKUP_DB_PROBE_TIMEOUT", c.ProbeTimeout},
		{"LINKUP_DB_PROBE_TTL", c.ProbeTTL},
	}
	for _, duration := range durations {
		if duration.value <= 0 {
			return fmt.Errorf("%s must be positive", duration.name)
		}
	}
	if c.ProfileMaxResponseBytes <= 0 || c.MaxHeaderBytes <= 0 || c.DatabaseMaxConns <= 0 {
		return errors.New("response, header and database limits must be positive")
	}
	if err := c.validateRuntime(); err != nil {
		return err
	}
	return c.validateRanking()
}

func (c Config) validateRuntime() error {
	if c.MaxActive < 1 || c.MaxActive > 1024 || c.MaxQueued < 0 || c.MaxQueued > 1024 {
		return errors.New("LINKUP_MAX_ACTIVE must be 1..1024 and LINKUP_MAX_QUEUED must be 0..1024")
	}
	if c.ReadySuccesses < 1 || c.ReadySuccesses > 20 {
		return errors.New("LINKUP_DB_READY_SUCCESSES must be between 1 and 20")
	}
	if c.ProbeTTL <= c.ProbeInterval || c.ProbeTTL-c.ProbeInterval <= c.ProbeTimeout {
		return errors.New("LINKUP_DB_PROBE_TTL must exceed the probe interval plus timeout")
	}
	return nil
}

func (c Config) validateRanking() error {
	host, port, err := net.SplitHostPort(c.RankingAddress)
	number, portErr := strconv.Atoi(port)
	if err != nil || host == "" || portErr != nil || number < 1 || number > 65535 {
		return errors.New("LINKUP_RANKING_ADDR must specify a host and TCP port")
	}
	if c.FeatureWorkers < 1 || c.FeatureWorkers > 100 {
		return errors.New("LINKUP_FEATURE_WORKERS must be between 1 and 100")
	}
	if c.RankingTimeout > c.RequestTimeout {
		return errors.New("LINKUP_RANKING_TIMEOUT must fit within LINKUP_REQUEST_TIMEOUT")
	}
	if c.WriteTimeout <= max(c.CommandTimeout, c.RequestTimeout) {
		return errors.New("LINKUP_WRITE_TIMEOUT must exceed command and request timeouts")
	}
	return nil
}

func validateDatabaseURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		return errors.New("DATABASE_URL must be an absolute postgres URL")
	}
	return nil
}

func valueOrDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
