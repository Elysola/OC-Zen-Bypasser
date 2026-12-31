package config

import (
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server   ServerConfig   `yaml:"server"`
	Upstream UpstreamConfig `yaml:"upstream"`
	Keys     []KeyConfig    `yaml:"keys"`
	Pool     PoolConfig     `yaml:"pool"`
	Retry    RetryConfig    `yaml:"retry"`
	Timeout  TimeoutConfig  `yaml:"timeout"`
	Session  SessionConfig  `yaml:"session"`
}

type ServerConfig struct {
	Listen      string `yaml:"listen"`
	AdminListen string `yaml:"adminListen"`
	AdminToken  string `yaml:"adminToken"`
	DBPath      string `yaml:"dbPath"`
}

type UpstreamConfig struct {
	Base   string `yaml:"base"`
	ApiKey string `yaml:"apiKey"`
}

type KeyConfig struct {
	Name    string   `yaml:"name"`
	Key     string   `yaml:"key"`
	Models  []string `yaml:"models"`
	Enabled *bool    `yaml:"enabled"`
}

type PoolConfig struct {
	Providers     ProvidersConfig `yaml:"providers"`
	MinHealthy    int             `yaml:"minHealthy"`
	CheckInterval time.Duration   `yaml:"checkInterval"`
	Validate      string          `yaml:"validate"`
}

type ProvidersConfig struct {
	Static      StaticConfig      `yaml:"static"`
	FreeSources FreeSourcesConfig `yaml:"freeSources"`
	LocalIPv6   LocalIPv6Config   `yaml:"localIPv6"`
}

type LocalIPv6Config struct {
	Enabled   bool   `yaml:"enabled"`
	Prefix    string `yaml:"prefix"`
	Interface string `yaml:"interface"`
	PoolSize  int    `yaml:"poolSize"`
}

type StaticConfig struct {
	Proxies []string `yaml:"proxies"`
}

type FreeSourcesConfig struct {
	Enabled bool     `yaml:"enabled"`
	URLs    []string `yaml:"urls"`
}

type RetryConfig struct {
	MaxRetries    int           `yaml:"maxRetries"`
	RetryStatuses []int         `yaml:"retryStatuses"`
	Cooldown      time.Duration `yaml:"cooldown"`
}

type TimeoutConfig struct {
	Connect   time.Duration `yaml:"connect"`
	TLS       time.Duration `yaml:"tls"`
	FirstByte time.Duration `yaml:"firstByte"`
	Total     time.Duration `yaml:"total"`
}

type SessionConfig struct {
	RotateEvery time.Duration `yaml:"rotateEvery"`
}

func Default() Config {
	return Config{
		Server: ServerConfig{
			Listen:      "127.0.0.1:8080",
			AdminListen: "127.0.0.1:8081",
			DBPath:      "oczen.db",
		},
		Upstream: UpstreamConfig{
			Base: "https://opencode.ai/zen/v1",
		},
		Pool: PoolConfig{
			MinHealthy:    1,
			CheckInterval: 60 * time.Second,
			Validate:      "full",
		},
		Retry: RetryConfig{
			MaxRetries:    3,
			RetryStatuses: []int{429, 401, 403, 408, 425, 500, 502, 503, 504},
			Cooldown:      30 * time.Second,
		},
		Timeout: TimeoutConfig{
			Connect:   10 * time.Second,
			TLS:       10 * time.Second,
			FirstByte: 3 * time.Second,
			Total:     300 * time.Second,
		},
		Session: SessionConfig{
			RotateEvery: 5 * time.Minute,
		},
	}
}

func Load(path string) (Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return cfg, fmt.Errorf("read config: %w", err)
		}
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return cfg, fmt.Errorf("parse config: %w", err)
		}
	}
	applyEnv(&cfg)
	if cfg.Upstream.Base == "" {
		return cfg, fmt.Errorf("upstream.base must not be empty")
	}
	return cfg, nil
}

func applyEnv(cfg *Config) {
	set := func(key string, apply func()) {
		if os.Getenv(key) != "" {
			apply()
		}
	}
	set("OCZEN_LISTEN", func() { cfg.Server.Listen = os.Getenv("OCZEN_LISTEN") })
	set("OCZEN_ADMIN_LISTEN", func() { cfg.Server.AdminListen = os.Getenv("OCZEN_ADMIN_LISTEN") })
	set("OCZEN_ADMIN_TOKEN", func() { cfg.Server.AdminToken = os.Getenv("OCZEN_ADMIN_TOKEN") })
	set("OCZEN_DB", func() { cfg.Server.DBPath = os.Getenv("OCZEN_DB") })
	set("OCZEN_UPSTREAM_BASE", func() { cfg.Upstream.Base = os.Getenv("OCZEN_UPSTREAM_BASE") })
	set("OCZEN_MAX_RETRIES", func() {
		var v int
		if _, err := fmt.Sscanf(os.Getenv("OCZEN_MAX_RETRIES"), "%d", &v); err == nil {
			cfg.Retry.MaxRetries = v
		}
	})
}
