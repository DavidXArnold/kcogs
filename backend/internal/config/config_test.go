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
