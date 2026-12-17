package api

import (
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/api/handlers"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cluster"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

// RouterOptions are the settings the routes depend on.
type RouterOptions struct {
	Version   string
	InCluster bool
	// AllowClusterChanges lets the UI upload kubeconfigs and connect,
	// disconnect, or remove clusters.
	AllowClusterChanges bool
	// RequiredCluster, when set, fails readiness until that cluster answers.
	RequiredCluster string
	// PricesLoaded is closed once prices loaded at startup are ready.
	PricesLoaded <-chan struct{}
	// ShuttingDown is closed when kcogs has been told to stop; readiness
	// then fails while requests in flight finish.
	ShuttingDown <-chan struct{}
}

// NewRouter creates and configures the HTTP router
func NewRouter(calculator *cogs.Calculator, dataProvider store.DataProvider, clusterManager *cluster.Manager, options RouterOptions) *chi.Mux {
	r := chi.NewRouter()

	// Probes answer before the request logger, so kubelet checks every few
	// seconds don't fill the log.
	probes := handlers.NewProbesHandler(clusterManager, options.RequiredCluster, options.PricesLoaded, options.ShuttingDown)
	r.Get("/healthz", probes.Healthz)
	r.Get("/readyz", probes.Readyz)

	// Middleware
	r.Group(func(r chi.Router) {
		r.Use(middleware.Logger)
		r.Use(middleware.Recoverer)
		r.Use(middleware.RequestID)
		r.Use(cors.Handler(cors.Options{
			AllowedOrigins:   []string{"*"},
			AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
			AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type"},
			ExposedHeaders:   []string{"Link"},
			AllowCredentials: true,
			MaxAge:           300,
		}))

		// Handlers
		healthHandler := handlers.NewHealthHandler()
		algorithmsHandler := handlers.NewAlgorithmsHandler(calculator)
		costsHandler := handlers.NewCostsHandler(calculator, dataProvider)
		clustersHandler := handlers.NewClustersHandler(clusterManager)

		// Routes
		r.Route("/api/v1", func(r chi.Router) {
			// Health
			r.Get("/health", healthHandler.ServeHTTP)
			r.Get("/config", handlers.SettingsHandler(handlers.SettingsResponse{
				Version:             options.Version,
				InCluster:           options.InCluster,
				AllowClusterChanges: options.AllowClusterChanges,
			}))

			// Reading clusters is always allowed
			r.Get("/kubeconfig", clustersHandler.GetKubeconfig)
			r.Get("/clusters", clustersHandler.ListClusters)

			// Changing them is not, in-cluster, unless turned on
			r.Group(func(r chi.Router) {
				r.Use(handlers.RequireClusterChanges(options.AllowClusterChanges))
				r.Post("/kubeconfig", clustersHandler.UploadKubeconfig)
				r.Delete("/contexts/{name}", clustersHandler.RemoveContext)
				r.Post("/clusters", clustersHandler.AddCluster)
				r.Delete("/clusters/{name}", clustersHandler.RemoveCluster)
			})

			// Algorithms
			r.Get("/algorithms", algorithmsHandler.List)
			r.Get("/algorithms/{id}", algorithmsHandler.Get)

			// Costs
			r.Get("/costs", costsHandler.GetCosts)
			r.Get("/costs/clusters", costsHandler.GetClusterCosts)
			r.Get("/costs/namespaces", costsHandler.GetNamespaceCosts)
		})

		// Serve embedded frontend for all other routes
		r.Handle("/*", NewSPAHandler())
	})

	return r
}
