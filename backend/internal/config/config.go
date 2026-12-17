package config

import (
	"fmt"
	"os"
	"strconv"

	"gopkg.in/yaml.v3"
)

// Config holds all application configuration
type Config struct {
	Server        ServerConfig        `yaml:"server"`
	Clusters      ClustersConfig      `yaml:"clusters"`
	AggregatedAPI AggregatedAPIConfig `yaml:"aggregatedApi"`
	Pricing       PricingConfig       `yaml:"pricing"`
	Log           LogConfig           `yaml:"log"`
}

// ClustersConfig says which clusters kcogs reads and whether people using
// the UI may change them.
type ClustersConfig struct {
	// InCluster reads the cluster kcogs runs in, with its service account.
	InCluster bool `yaml:"inCluster"`
	// InClusterName names that cluster in the UI and API.
	InClusterName string `yaml:"inClusterName"`
	// Kubeconfig is a kubeconfig file read at startup; every context in it
	// is connected.
	Kubeconfig string `yaml:"kubeconfig"`
	// AllowChanges lets the UI upload kubeconfigs and connect, disconnect,
	// or remove clusters. Unset, it is on locally and off in-cluster, where
	// anyone who can reach the UI would otherwise make kcogs use their
	// credentials.
	AllowChanges *bool `yaml:"allowChanges"`
}

// AggregatedAPIConfig serves cost.kcogs.io/v1alpha1 as a Kubernetes
// aggregated API, for kubectl and other Kubernetes clients.
type AggregatedAPIConfig struct {
	Enabled bool `yaml:"enabled"`
	// SecurePort is the HTTPS port kube-apiserver forwards requests to.
	SecurePort int `yaml:"securePort"`
	// TLSCertFile and TLSKeyFile are the serving certificate and key. The
	// files are read again when they change.
	TLSCertFile string `yaml:"tlsCertFile"`
	TLSKeyFile  string `yaml:"tlsKeyFile"`
}

// ChangesAllowed reports whether the UI may change which clusters are read.
func (c ClustersConfig) ChangesAllowed() bool {
	if c.AllowChanges != nil {
		return *c.AllowChanges
	}
	return !c.InCluster
}

// ServerConfig holds HTTP server settings
type ServerConfig struct {
	Port int `yaml:"port"`
	// ShutdownDelaySeconds is how long kcogs keeps serving after it is told
	// to stop, reporting not ready, before it closes its ports. Kubernetes
	// can still send a pod requests for a moment after stopping it; the
	// delay lets those finish.
	ShutdownDelaySeconds int `yaml:"shutdownDelaySeconds"`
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
		Clusters: ClustersConfig{
			InClusterName: "in-cluster",
		},
		AggregatedAPI: AggregatedAPIConfig{
			SecurePort: 8443,
		},
		Pricing: PricingConfig{
			RefreshIntervalMinutes: 60,
		},
		Log: LogConfig{
			Level: "info",
		},
	}
}

// Load reads configuration from the file, then the environment, then the
// overrides (such as command-line flags), each taking precedence over the
// last, and validates the result.
func Load(path string, overrides ...func(*Config)) (*Config, error) {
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

	// Override with environment variables, then the caller's overrides
	cfg.loadFromEnv()
	for _, override := range overrides {
		override(cfg)
	}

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

	if inCluster := os.Getenv("KCOGS_IN_CLUSTER"); inCluster != "" {
		if b, err := strconv.ParseBool(inCluster); err == nil {
			c.Clusters.InCluster = b
		}
	}

	if name := os.Getenv("KCOGS_CLUSTER_NAME"); name != "" {
		c.Clusters.InClusterName = name
	}

	if path := os.Getenv("KCOGS_KUBECONFIG"); path != "" {
		c.Clusters.Kubeconfig = path
	}

	if allow := os.Getenv("KCOGS_ALLOW_CLUSTER_CHANGES"); allow != "" {
		if b, err := strconv.ParseBool(allow); err == nil {
			c.Clusters.AllowChanges = &b
		}
	}

	if enabled := os.Getenv("KCOGS_AGGREGATED_API"); enabled != "" {
		if b, err := strconv.ParseBool(enabled); err == nil {
			c.AggregatedAPI.Enabled = b
		}
	}

	if port := os.Getenv("KCOGS_SECURE_PORT"); port != "" {
		if p, err := strconv.Atoi(port); err == nil {
			c.AggregatedAPI.SecurePort = p
		}
	}

	if file := os.Getenv("KCOGS_TLS_CERT_FILE"); file != "" {
		c.AggregatedAPI.TLSCertFile = file
	}

	if file := os.Getenv("KCOGS_TLS_KEY_FILE"); file != "" {
		c.AggregatedAPI.TLSKeyFile = file
	}

	if delay := os.Getenv("KCOGS_SHUTDOWN_DELAY_SECONDS"); delay != "" {
		if d, err := strconv.Atoi(delay); err == nil {
			c.Server.ShutdownDelaySeconds = d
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

	if c.Server.ShutdownDelaySeconds < 0 {
		return fmt.Errorf("invalid shutdown delay: %d seconds", c.Server.ShutdownDelaySeconds)
	}

	if c.Pricing.RefreshIntervalMinutes < 1 {
		return fmt.Errorf("pricing refresh interval must be at least 1 minute")
	}

	if c.Clusters.InCluster && c.Clusters.InClusterName == "" {
		return fmt.Errorf("the in-cluster cluster needs a name")
	}

	if err := c.AggregatedAPI.validate(c.Clusters, c.Server.Port); err != nil {
		return err
	}

	validLevels := map[string]bool{"debug": true, "info": true, "warn": true, "error": true}
	if !validLevels[c.Log.Level] {
		return fmt.Errorf("invalid log level: %s", c.Log.Level)
	}

	return nil
}

func (a AggregatedAPIConfig) validate(clusters ClustersConfig, httpPort int) error {
	if !a.Enabled {
		return nil
	}
	if !clusters.InCluster {
		return fmt.Errorf("the aggregated API reports on the cluster kcogs runs in, so it needs in-cluster mode")
	}
	if a.SecurePort < 1 || a.SecurePort > 65535 {
		return fmt.Errorf("invalid secure port: %d", a.SecurePort)
	}
	if a.SecurePort == httpPort {
		return fmt.Errorf("the secure port and the HTTP port are both %d", httpPort)
	}
	if a.TLSCertFile == "" || a.TLSKeyFile == "" {
		return fmt.Errorf("the aggregated API needs a TLS certificate and key")
	}
	return nil
}
