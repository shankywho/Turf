package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shankywho/turf/backend/internal/config"
	"github.com/shankywho/turf/backend/internal/db"
	"github.com/shankywho/turf/backend/internal/game"
	httpapi "github.com/shankywho/turf/backend/internal/http"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/rediscoord"
	"github.com/shankywho/turf/backend/internal/session"
	"github.com/shankywho/turf/backend/internal/ws"
)

const pruneInterval = 10 * time.Minute

type redisPinger struct {
	client *redis.Client
}

func (r redisPinger) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		os.Exit(1)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: cfg.LogLevel,
	}))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPostgresPool(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to connect to postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := db.Migrate(ctx, pool, logger); err != nil {
		logger.Error("failed to run migrations", "error", err)
		os.Exit(1)
	}

	redisClient, err := db.NewRedisClient(ctx, cfg.RedisURL)
	if err != nil {
		logger.Error("failed to connect to redis", "error", err)
		os.Exit(1)
	}
	defer func() {
		_ = redisClient.Close()
	}()

	store := session.NewStore(pool)
	repo := game.NewRepository(pool)
	guard := rediscoord.NewGuard(redisClient)
	bus := rediscoord.NewRedisBus(redisClient, logger)
	presence := rediscoord.NewPresence(redisClient)
	captureSvc := game.NewService(repo, guard, bus, logger)

	hub := ws.NewHub(ws.HubConfig{
		AllowedOrigins: cfg.AllowedOrigins,
		Snapshots:      repo,
		Captures:       captureSvc,
		Sessions:       store,
		Presence:       presence,
		IsBusReady:     bus.Ready,
		Logger:         logger,
	})

	bgCtx, cancelBG := context.WithCancel(context.Background())
	var bgWG sync.WaitGroup

	// Redis Pub/Sub subscriber loop
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		_ = bus.Run(bgCtx, hub.HandleBusEvent, func() {
			hub.OnBusReconnect(bgCtx)
		})
	}()

	// Wait briefly for initial Pub/Sub confirmation so /readyz starts healthy quickly.
	select {
	case <-bus.ReadyCh():
	case <-time.After(3 * time.Second):
		logger.Warn("redis pubsub did not confirm readiness within 3s; continuing while retrying")
	}

	// Presence heartbeat & throttled online count broadcast loop
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		hub.RunPresenceLoop(bgCtx)
	}()

	// Periodic board_events retention pruning
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		ticker := time.NewTicker(pruneInterval)
		defer ticker.Stop()
		for {
			select {
			case <-bgCtx.Done():
				return
			case <-ticker.C:
				pCtx, cancel := context.WithTimeout(bgCtx, 10*time.Second)
				deleted, err := repo.PruneEvents(pCtx, protocol.RetainedEvents)
				cancel()
				if err != nil {
					logger.Warn("event pruning failed", "error", err)
				} else if deleted > 0 {
					logger.Info("pruned old board events", "deleted", deleted)
				}
			}
		}
	}()

	handlers := httpapi.NewHandlers(store, pool, redisPinger{client: redisClient}, logger)
	handlers.SetEventsStore(repo)
	handlers.SetEventBus(bus, bus.Ready)

	router := httpapi.NewRouter(handlers, httpapi.RouterConfig{
		AllowedOrigins:         cfg.AllowedOrigins,
		TrustProxy:             cfg.TrustProxy,
		RateLimitSessionPerMin: cfg.RateLimitSessionPerMin,
		RateLimiter:            httpapi.NewRedisRateLimitCounter(redisClient),
		WSHandler:              hub.ServeWS,
		Logger:                 logger,
	})

	// WriteTimeout is intentionally 0 so hijacked WebSocket connections are never killed;
	// REST handlers enforce explicit per-operation context timeouts.
	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      0,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		logger.Info("starting turf backend", "addr", srv.Addr, "allowed_origins", cfg.AllowedOrigins)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down gracefully")

	// 1. Close WS clients cleanly with StatusGoingAway.
	hub.CloseAll()

	// 2. Cancel and await background loops.
	cancelBG()
	bgWG.Wait()

	// 3. Drain HTTP server.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown error", "error", err)
	}
	// Deferred redisClient.Close() and pool.Close() run last.
}
