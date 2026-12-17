package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/api"
	costv1alpha1 "github.com/johnjeffers/infra-utilities/kcogs/backend/internal/apis/cost/v1alpha1"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cluster"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs/algorithms"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/config"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/costapi"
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
	aggregatedAPI := flags.Bool("aggregated-api", false, "Serve cost.kcogs.io as a Kubernetes aggregated API (same as KCOGS_AGGREGATED_API=true)")
	securePort := flags.Int("secure-port", 0, "HTTPS port for the aggregated API (same as KCOGS_SECURE_PORT)")
	tlsCertFile := flags.String("tls-cert-file", "", "Serving certificate for the aggregated API (same as KCOGS_TLS_CERT_FILE)")
	tlsKeyFile := flags.String("tls-private-key-file", "", "Serving key for the aggregated API (same as KCOGS_TLS_KEY_FILE)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath, func(c *config.Config) {
		if *inCluster {
			c.Clusters.InCluster = true
		}
		if *aggregatedAPI {
			c.AggregatedAPI.Enabled = true
		}
		if *securePort != 0 {
			c.AggregatedAPI.SecurePort = *securePort
		}
		if *tlsCertFile != "" {
			c.AggregatedAPI.TLSCertFile = *tlsCertFile
		}
		if *tlsKeyFile != "" {
			c.AggregatedAPI.TLSKeyFile = *tlsKeyFile
		}
	})
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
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
	// serving lasts past ctx, through the shutdown delay
	serving, stopServing := context.WithCancel(context.Background())
	defer stopServing()
	server := api.NewServer(cfg, calculator, dataProvider, clusterManager, api.RouterOptions{
		Version:             version,
		InCluster:           cfg.Clusters.InCluster,
		AllowClusterChanges: cfg.Clusters.ChangesAllowed(),
		RequiredCluster:     requiredCluster(cfg.Clusters),
		PricesLoaded:        pricingService.Preloaded(),
		ShuttingDown:        shuttingDown,
	}, logger)

	// The aggregated API starts first: if it can't, kcogs exits rather than
	// run without the API it was asked to serve.
	aggregatedErr := make(chan error, 1)
	if cfg.AggregatedAPI.Enabled {
		source := costapi.NewSource(dataProvider, calculator, cfg.Clusters.InClusterName)
		serve, err := startAggregated(serving, cfg.AggregatedAPI, source, cfg.Clusters.InClusterName)
		if err != nil {
			return err
		}
		go func() { aggregatedErr <- serve() }()
		logger.Info("serving the aggregated API", "group", costv1alpha1.GroupVersion, "securePort", cfg.AggregatedAPI.SecurePort)
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Start() }()
	logger.Info("kcogs started", "version", version, "port", cfg.Server.Port,
		"inCluster", cfg.Clusters.InCluster, "allowClusterChanges", cfg.Clusters.ChangesAllowed(),
		"aggregatedAPI", cfg.AggregatedAPI.Enabled)

	select {
	case err := <-serveErr:
		// The server stopped on its own, such as when the port is taken
		return fmt.Errorf("serving: %w", err)
	case err := <-aggregatedErr:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		server.Shutdown(shutdownCtx)
		return err
	case <-ctx.Done():
	}

	// Report not ready and keep serving for the delay, so requests Kubernetes
	// still routes here finish before the port closes
	close(shuttingDown)
	if delay := time.Duration(cfg.Server.ShutdownDelaySeconds) * time.Second; delay > 0 {
		logger.Info("shutting down after a delay", "delay", delay.String())
		time.Sleep(delay)
	}
	stopServing()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	if cfg.AggregatedAPI.Enabled {
		// The aggregated API shuts down once serving stops; wait for it
		if err := <-aggregatedErr; err != nil {
			return err
		}
	}
	logger.Info("kcogs stopped")
	return nil
}

// newInClusterClient is the client the aggregated API asks kube-apiserver
// with. Tests replace it.
var newInClusterClient = cluster.InClusterClient

// startAggregated starts the aggregated API. Tests replace it.
var startAggregated = startAggregatedAPI

// startAggregatedAPI reads the authentication ConfigMap, binds the secure
// port, and returns a function that serves until ctx is done.
func startAggregatedAPI(ctx context.Context, cfg config.AggregatedAPIConfig, source costapi.Source, clusterName string) (func() error, error) {
	client, err := newInClusterClient()
	if err != nil {
		return nil, fmt.Errorf("aggregated API: %w", err)
	}
	delegation, err := costapi.NewDelegation(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("aggregated API: %w", err)
	}
	handler := costapi.Secure(costapi.NewHandler(source, clusterName), delegation.Authenticator, delegation.Authorizer, delegation.RequestHeader)
	server, err := costapi.NewSecureServer(cfg.TLSCertFile, cfg.TLSKeyFile, handler)
	if err != nil {
		return nil, fmt.Errorf("aggregated API: %w", err)
	}
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", cfg.SecurePort))
	if err != nil {
		return nil, fmt.Errorf("aggregated API: %w", err)
	}
	return func() error { return server.Serve(ctx, listener, shutdownTimeout) }, nil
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
