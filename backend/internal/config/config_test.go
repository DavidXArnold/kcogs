package config

import (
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
