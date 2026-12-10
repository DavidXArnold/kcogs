package config

import (
	"fmt"
	"os"
	"strconv"

	"gopkg.in/yaml.v3"
)

// Config holds all application configuration
type Config struct {
	Server  ServerConfig  `yaml:"server"`
	Pricing PricingConfig `yaml:"pricing"`
	Log     LogConfig     `yaml:"log"`
}

// ServerConfig holds HTTP server settings
type ServerConfig struct {
	Port int `yaml:"port"`
}

// PricingConfig holds cloud pricing settings. AWS uses the SDK's default
// credential chain (AWS_PROFILE and so on) and Azure needs no credentials.
type PricingConfig struct {
	RefreshIntervalMinutes int `yaml:"refreshIntervalMinutes"`
	// GCPAPIKey reads GCP prices from the Cloud Billing Catalog. It needs
	// only the Cloud Billing API enabled in its project. Prefer setting it
	// with KCOGS_GCP_API_KEY over writing it in a config file.
	GCPAPIKey string `yaml:"gcpApiKey"`
}

// LogConfig holds logging settings
type LogConfig struct {
	Level string `yaml:"level"`
}

// DefaultConfig returns configuration with sensible defaults
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			Port: 8080,
		},
		Pricing: PricingConfig{
			RefreshIntervalMinutes: 60,
		},
		Log: LogConfig{
			Level: "info",
		},
	}
}

// Load reads configuration from file and environment
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()

	// Load from file if provided
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading config file: %w", err)
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parsing config file: %w", err)
		}
	}

	// Override with environment variables
	cfg.loadFromEnv()

	// Validate
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	return cfg, nil
}

// loadFromEnv overrides config values from environment variables
func (c *Config) loadFromEnv() {
	if port := os.Getenv("KCOGS_PORT"); port != "" {
		if p, err := strconv.Atoi(port); err == nil {
			c.Server.Port = p
		}
	}

	if level := os.Getenv("KCOGS_LOG_LEVEL"); level != "" {
		c.Log.Level = level
	}

	if key := os.Getenv("KCOGS_GCP_API_KEY"); key != "" {
		c.Pricing.GCPAPIKey = key
	}

	if interval := os.Getenv("KCOGS_PRICING_REFRESH_MINUTES"); interval != "" {
		if i, err := strconv.Atoi(interval); err == nil {
			c.Pricing.RefreshIntervalMinutes = i
		}
	}
}

// Validate checks the configuration for errors
func (c *Config) Validate() error {
	if c.Server.Port < 1 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid port: %d", c.Server.Port)
	}

	if c.Pricing.RefreshIntervalMinutes < 1 {
		return fmt.Errorf("pricing refresh interval must be at least 1 minute")
	}

	validLevels := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	if !validLevels[c.Log.Level] {
		return fmt.Errorf("invalid log level: %s", c.Log.Level)
	}

	return nil
}
