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

func main() {
	configPath := flag.String("config", "", "Path to config file")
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

	// Create cluster manager
	clusterManager := cluster.NewManager()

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
	server := api.NewServer(cfg, calculator, dataProvider, clusterManager, logger)

	// Graceful shutdown
	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGTERM)

	go func() {
		if err := server.Start(); err != nil {
			logger.Error("server error", "error", err)
		}
	}()

	logger.Info("kcogs started", "port", cfg.Server.Port)

	<-done

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		logger.Error("shutdown error", "error", err)
	}

	logger.Info("kcogs stopped")
}
