package main

import (
	"context"
	"flag"
	"fmt"
	"io"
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
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		slog.Error("kcogs failed", "error", err)
		os.Exit(1)
	}
}

// shutdownTimeout bounds waiting for requests in flight when kcogs stops.
const shutdownTimeout = 30 * time.Second

// run starts kcogs with the given command-line arguments and logs to logOut.
// It serves until ctx is done, then shuts down gracefully.
func run(ctx context.Context, args []string, logOut io.Writer) error {
	flags := flag.NewFlagSet("kcogs", flag.ContinueOnError)
	configPath := flags.String("config", "", "Path to config file")
	inCluster := flags.Bool("in-cluster", false, "Read the cluster kcogs runs in (same as KCOGS_IN_CLUSTER=true)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if *inCluster {
		cfg.Clusters.InCluster = true
	}

	// Validate has checked the level, so it always parses
	var level slog.Level
	_ = level.UnmarshalText([]byte(cfg.Log.Level))
	logger := slog.New(slog.NewJSONHandler(logOut, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	registry := cogs.NewRegistry()
	for _, algorithm := range []cogs.Algorithm{
		&algorithms.RequestBasedAlgorithm{},
		&algorithms.CapacityBasedAlgorithm{},
	} {
		if err := registry.Register(algorithm); err != nil {
			return fmt.Errorf("registering algorithm: %w", err)
		}
	}
	calculator := cogs.NewCalculator(registry)

	// Connect the clusters the configuration names
	clusterManager := cluster.NewManager()
	connectConfiguredClusters(cfg.Clusters, clusterManager, logger)

	// Credentials are loaded on first use, so a cluster on one cloud needs no
	// credentials for the others.
	pricingService := pricing.NewService(pricing.Options{
		CacheTTL:  time.Duration(cfg.Pricing.RefreshIntervalMinutes) * time.Minute,
		GCPAPIKey: cfg.Pricing.GCPAPIKey,
	})
	pricingService.Preload()
	if cfg.Pricing.GCPAPIKey == "" {
		logger.Info("GCP pricing is off; set KCOGS_GCP_API_KEY to price GKE nodes")
	}

	dataProvider := store.NewClusterDataProvider(clusterManager, pricingService)
	shuttingDown := make(chan struct{})
	server := api.NewServer(cfg, calculator, dataProvider, clusterManager, api.RouterOptions{
		Version:             version,
		InCluster:           cfg.Clusters.InCluster,
		AllowClusterChanges: cfg.Clusters.ChangesAllowed(),
		RequiredCluster:     requiredCluster(cfg.Clusters),
		PricesLoaded:        pricingService.Preloaded(),
		ShuttingDown:        shuttingDown,
	}, logger)

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Start() }()
	logger.Info("kcogs started", "version", version, "port", cfg.Server.Port,
		"inCluster", cfg.Clusters.InCluster, "allowClusterChanges", cfg.Clusters.ChangesAllowed())

	select {
	case err := <-serveErr:
		// The server stopped on its own, such as when the port is taken
		return fmt.Errorf("serving: %w", err)
	case <-ctx.Done():
	}

	// Report not ready and keep serving for the delay, so requests Kubernetes
	// still routes here finish before the port closes
	close(shuttingDown)
	if delay := time.Duration(cfg.Server.ShutdownDelaySeconds) * time.Second; delay > 0 {
		logger.Info("shutting down after a delay", "delay", delay.String())
		time.Sleep(delay)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	logger.Info("kcogs stopped")
	return nil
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
