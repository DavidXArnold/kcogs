package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/api"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cluster"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs/algorithms"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/config"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/pricing"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	configPath := flag.String("config", "", "Path to config file")
	inCluster := flag.Bool("in-cluster", false, "Read the cluster kcogs runs in (same as KCOGS_IN_CLUSTER=true)")
	flag.Parse()

	// Load config
	cfg, err := config.Load(*configPath)
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	// Setup logger
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.Log.Level)); err != nil {
		level = slog.LevelInfo
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: level,
	}))
	slog.SetDefault(logger)

	if *inCluster {
		cfg.Clusters.InCluster = true
	}

	// Setup algorithm registry
	registry := cogs.NewRegistry()
	for _, algorithm := range []cogs.Algorithm{
		&algorithms.RequestBasedAlgorithm{},
		&algorithms.CapacityBasedAlgorithm{},
	} {
		if err := registry.Register(algorithm); err != nil {
			logger.Error("failed to register algorithm", "error", err)
			os.Exit(1)
		}
	}

	// Create calculator
	calculator := cogs.NewCalculator(registry)

	// Create cluster manager, and connect the clusters configuration names
	clusterManager := cluster.NewManager()
	connectConfiguredClusters(cfg.Clusters, clusterManager, logger)

	// Create the pricing service. Credentials are loaded on first use, so a
	// cluster on one cloud needs no credentials for the others.
	pricingService := pricing.NewService(pricing.Options{
		CacheTTL:  time.Duration(cfg.Pricing.RefreshIntervalMinutes) * time.Minute,
		GCPAPIKey: cfg.Pricing.GCPAPIKey,
	})
	pricingService.Preload()
	if cfg.Pricing.GCPAPIKey == "" {
		logger.Info("GCP pricing is off; set KCOGS_GCP_API_KEY to price GKE nodes")
	}

	// Create cluster-backed data provider
	dataProvider := store.NewClusterDataProvider(clusterManager, pricingService)

	// Create and start server
	server := api.NewServer(cfg, calculator, dataProvider, clusterManager, api.RouterOptions{
		Version:             version,
		InCluster:           cfg.Clusters.InCluster,
		AllowClusterChanges: cfg.Clusters.ChangesAllowed(),
		RequiredCluster:     requiredCluster(cfg.Clusters),
		PricesLoaded:        pricingService.Preloaded(),
	}, logger)

	// Graceful shutdown
	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGTERM)

	go func() {
		if err := server.Start(); err != nil {
			logger.Error("server error", "error", err)
		}
	}()

	logger.Info("kcogs started", "version", version, "port", cfg.Server.Port,
		"inCluster", cfg.Clusters.InCluster, "allowClusterChanges", cfg.Clusters.ChangesAllowed())

	<-done

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		logger.Error("shutdown error", "error", err)
	}

	logger.Info("kcogs stopped")
}

// clusterConnectTimeout bounds connecting the configured clusters at startup.
const clusterConnectTimeout = 30 * time.Second

// requiredCluster is the cluster readiness waits for: the one kcogs runs in.
func requiredCluster(cfg config.ClustersConfig) string {
	if cfg.InCluster {
		return cfg.InClusterName
	}
	return ""
}

// connectConfiguredClusters connects the contexts of a mounted kubeconfig and
// the cluster kcogs runs in. Failures are logged, not fatal. A kubeconfig
// context that doesn't answer is left out until kcogs restarts, as with one
// connected through the UI; the in-cluster cluster is always added, and
// readiness waits until it answers.
func connectConfiguredClusters(cfg config.ClustersConfig, manager *cluster.Manager, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), clusterConnectTimeout)
	defer cancel()
	if cfg.Kubeconfig != "" {
		connected, err := manager.LoadKubeconfigFile(ctx, cfg.Kubeconfig)
		if len(connected) > 0 {
			logger.Info("connected kubeconfig contexts", "path", cfg.Kubeconfig, "contexts", connected)
		}
		if err != nil {
			logger.Error("some kubeconfig contexts did not connect", "path", cfg.Kubeconfig, "error", err)
		}
	}
	if cfg.InCluster {
		if err := manager.AddInCluster(cfg.InClusterName); err != nil {
			logger.Error("connecting to the cluster kcogs runs in failed", "name", cfg.InClusterName, "error", err)
		} else {
			logger.Info("connected to the cluster kcogs runs in", "name", cfg.InClusterName)
		}
	}
}
