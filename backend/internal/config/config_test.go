package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClusterChangesDefaultByMode(t *testing.T) {
	require.True(t, ClustersConfig{}.ChangesAllowed(), "allowed locally")
	require.False(t, ClustersConfig{InCluster: true}.ChangesAllowed(), "off in-cluster")

	allow := true
	require.True(t, ClustersConfig{InCluster: true, AllowChanges: &allow}.ChangesAllowed(), "turned on in-cluster")
	deny := false
	require.False(t, ClustersConfig{AllowChanges: &deny}.ChangesAllowed(), "turned off locally")
}

func TestClusterSettingsFromEnvironment(t *testing.T) {
	t.Setenv("KCOGS_IN_CLUSTER", "true")
	t.Setenv("KCOGS_CLUSTER_NAME", "prod-east")
	t.Setenv("KCOGS_KUBECONFIG", "/etc/kcogs/kubeconfig")
	t.Setenv("KCOGS_ALLOW_CLUSTER_CHANGES", "true")

	cfg, err := Load("")
	require.NoError(t, err)
	require.True(t, cfg.Clusters.InCluster)
	require.Equal(t, "prod-east", cfg.Clusters.InClusterName)
	require.Equal(t, "/etc/kcogs/kubeconfig", cfg.Clusters.Kubeconfig)
	require.True(t, cfg.Clusters.ChangesAllowed())
}

func TestInClusterNameDefaults(t *testing.T) {
	t.Setenv("KCOGS_IN_CLUSTER", "true")
	cfg, err := Load("")
	require.NoError(t, err)
	require.Equal(t, "in-cluster", cfg.Clusters.InClusterName)
	require.False(t, cfg.Clusters.ChangesAllowed())
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kcogs.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestClusterSettingsFromFile(t *testing.T) {
	path := writeConfig(t, `
clusters:
  inCluster: true
  inClusterName: prod-east
  kubeconfig: /etc/kcogs/kubeconfig
  allowChanges: true
`)
	cfg, err := Load(path)
	require.NoError(t, err)
	require.True(t, cfg.Clusters.InCluster)
	require.Equal(t, "prod-east", cfg.Clusters.InClusterName)
	require.Equal(t, "/etc/kcogs/kubeconfig", cfg.Clusters.Kubeconfig)
	require.True(t, cfg.Clusters.ChangesAllowed())
}

func TestEnvironmentOverridesFile(t *testing.T) {
	path := writeConfig(t, "clusters:\n  inClusterName: from-file\n  allowChanges: true\n")
	t.Setenv("KCOGS_CLUSTER_NAME", "from-env")
	t.Setenv("KCOGS_ALLOW_CLUSTER_CHANGES", "false")
	cfg, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, "from-env", cfg.Clusters.InClusterName)
	require.False(t, cfg.Clusters.ChangesAllowed())
}

func TestInvalidBooleansInTheEnvironmentAreIgnored(t *testing.T) {
	t.Setenv("KCOGS_IN_CLUSTER", "yes please")
	t.Setenv("KCOGS_ALLOW_CLUSTER_CHANGES", "maybe")
	cfg, err := Load("")
	require.NoError(t, err)
	require.False(t, cfg.Clusters.InCluster)
	require.Nil(t, cfg.Clusters.AllowChanges, "left unset, so the mode decides")
}

func TestInClusterNeedsAName(t *testing.T) {
	path := writeConfig(t, "clusters:\n  inCluster: true\n  inClusterName: \"\"\n")
	_, err := Load(path)
	require.ErrorContains(t, err, "the in-cluster cluster needs a name")
}

func TestLoadErrors(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
	require.ErrorContains(t, err, "reading config file")

	_, err = Load(writeConfig(t, "server: [not, a, map"))
	require.ErrorContains(t, err, "parsing config file")

	_, err = Load(writeConfig(t, "server:\n  port: 70000\n"))
	require.ErrorContains(t, err, "invalid port")

	_, err = Load(writeConfig(t, "pricing:\n  refreshIntervalMinutes: 0\n"))
	require.ErrorContains(t, err, "refresh interval")

	_, err = Load(writeConfig(t, "log:\n  level: loud\n"))
	require.ErrorContains(t, err, "invalid log level")
}

func TestOtherSettingsFromEnvironment(t *testing.T) {
	t.Setenv("KCOGS_PORT", "9090")
	t.Setenv("KCOGS_LOG_LEVEL", "debug")
	t.Setenv("KCOGS_GCP_API_KEY", "key")
	t.Setenv("KCOGS_PRICING_REFRESH_MINUTES", "15")
	cfg, err := Load("")
	require.NoError(t, err)
	require.Equal(t, 9090, cfg.Server.Port)
	require.Equal(t, "debug", cfg.Log.Level)
	require.Equal(t, "key", cfg.Pricing.GCPAPIKey)
	require.Equal(t, 15, cfg.Pricing.RefreshIntervalMinutes)
}

func TestAggregatedAPIIsOffByDefault(t *testing.T) {
	cfg, err := Load("")
	require.NoError(t, err)
	require.Equal(t, AggregatedAPIConfig{SecurePort: 8443}, cfg.AggregatedAPI)
}

func aggregatedEnv(t *testing.T) {
	t.Helper()
	t.Setenv("KCOGS_IN_CLUSTER", "true")
	t.Setenv("KCOGS_AGGREGATED_API", "true")
	t.Setenv("KCOGS_SECURE_PORT", "9443")
	t.Setenv("KCOGS_TLS_CERT_FILE", "/certs/tls.crt")
	t.Setenv("KCOGS_TLS_KEY_FILE", "/certs/tls.key")
}

func TestAggregatedAPIFromEnvironment(t *testing.T) {
	aggregatedEnv(t)
	cfg, err := Load("")
	require.NoError(t, err)
	require.Equal(t, AggregatedAPIConfig{Enabled: true, SecurePort: 9443, TLSCertFile: "/certs/tls.crt", TLSKeyFile: "/certs/tls.key"}, cfg.AggregatedAPI)
}

func TestAggregatedAPIFromFile(t *testing.T) {
	path := writeConfig(t, `
clusters:
  inCluster: true
aggregatedApi:
  enabled: true
  securePort: 10443
  tlsCertFile: /a.crt
  tlsKeyFile: /a.key
`)
	cfg, err := Load(path)
	require.NoError(t, err)
	require.Equal(t, AggregatedAPIConfig{Enabled: true, SecurePort: 10443, TLSCertFile: "/a.crt", TLSKeyFile: "/a.key"}, cfg.AggregatedAPI)
}

func TestInvalidAggregatedAPIEnvironmentIsIgnored(t *testing.T) {
	t.Setenv("KCOGS_AGGREGATED_API", "sure")
	t.Setenv("KCOGS_SECURE_PORT", "https")
	cfg, err := Load("")
	require.NoError(t, err)
	require.False(t, cfg.AggregatedAPI.Enabled)
	require.Equal(t, 8443, cfg.AggregatedAPI.SecurePort)
}

func TestAggregatedAPIValidation(t *testing.T) {
	aggregatedEnv(t)
	cases := map[string]struct {
		set  map[string]string
		want string
	}{
		"needs in-cluster mode": {map[string]string{"KCOGS_IN_CLUSTER": "false"}, "needs in-cluster mode"},
		"port in range":         {map[string]string{"KCOGS_SECURE_PORT": "70000"}, "invalid secure port"},
		"ports differ":          {map[string]string{"KCOGS_SECURE_PORT": "8080"}, "both 8080"},
		"needs a certificate":   {map[string]string{"KCOGS_TLS_CERT_FILE": ""}, "needs a TLS certificate and key"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			for k, v := range c.set {
				t.Setenv(k, v)
			}
			_, err := Load("")
			require.ErrorContains(t, err, c.want)
		})
	}

	t.Setenv("KCOGS_TLS_KEY_FILE", "")
	_, err := Load("")
	require.ErrorContains(t, err, "needs a TLS certificate and key")
}

func TestOverridesApplyAfterTheEnvironmentAndBeforeValidation(t *testing.T) {
	aggregatedEnv(t)
	t.Setenv("KCOGS_IN_CLUSTER", "false")
	// Invalid as loaded, valid once the flag turns in-cluster mode on
	cfg, err := Load("", func(c *Config) { c.Clusters.InCluster = true })
	require.NoError(t, err)
	require.True(t, cfg.AggregatedAPI.Enabled)

	_, err = Load("", func(c *Config) { c.Clusters.InCluster, c.AggregatedAPI.SecurePort = true, 0 })
	require.ErrorContains(t, err, "invalid secure port")
}

func TestShutdownDelay(t *testing.T) {
	cfg, err := Load("")
	require.NoError(t, err)
	require.Zero(t, cfg.Server.ShutdownDelaySeconds, "no delay by default")

	t.Setenv("KCOGS_SHUTDOWN_DELAY_SECONDS", "5")
	cfg, err = Load("")
	require.NoError(t, err)
	require.Equal(t, 5, cfg.Server.ShutdownDelaySeconds)

	t.Setenv("KCOGS_SHUTDOWN_DELAY_SECONDS", "soon")
	cfg, err = Load(writeConfig(t, "server:\n  shutdownDelaySeconds: 3\n"))
	require.NoError(t, err)
	require.Equal(t, 3, cfg.Server.ShutdownDelaySeconds, "an invalid variable is ignored")

	t.Setenv("KCOGS_SHUTDOWN_DELAY_SECONDS", "-1")
	_, err = Load("")
	require.ErrorContains(t, err, "invalid shutdown delay")
}
