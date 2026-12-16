package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cluster"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/cogs"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/config"
	"github.com/johnjeffers/infra-utilities/kcogs/backend/internal/store"
)

func TestServerStartsAndShutsDown(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())

	cfg := config.DefaultConfig()
	cfg.Server.Port = port
	server := NewServer(cfg, cogs.NewCalculator(cogs.NewRegistry()), store.NewMemoryStore(), cluster.NewManager(),
		RouterOptions{}, slog.New(slog.NewTextHandler(io.Discard, nil)))

	started := make(chan error, 1)
	go func() { started <- server.Start() }()
	require.Eventually(t, func() bool {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, server.Shutdown(context.Background()))
	require.True(t, errors.Is(<-started, http.ErrServerClosed))
}
