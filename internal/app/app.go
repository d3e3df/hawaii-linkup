package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"hawaii-linkup/internal/adapter/profilehttp"
	"hawaii-linkup/internal/config"
	domainerrors "hawaii-linkup/internal/domain/errors"
	"hawaii-linkup/internal/ranking"
	"hawaii-linkup/internal/repository/postgres"
	"hawaii-linkup/internal/service/block"
	"hawaii-linkup/internal/service/feed"
	"hawaii-linkup/internal/service/profile"
	"hawaii-linkup/internal/service/reaction"
	"hawaii-linkup/internal/service/recommendation"
	httpapi "hawaii-linkup/internal/transport/http"
)

type Storage interface {
	feed.UserStorage
	reaction.Storage
	block.Storage
	profile.Storage
	httpapi.PairStorage
}

func NewServer(settings config.Config, logger *slog.Logger, store Storage, options ...httpapi.Option) (*http.Server, error) {
	if err := settings.Validate(); err != nil {
		return nil, err
	}
	profiles, err := newProfileClient(settings)
	if err != nil {
		return nil, err
	}
	return newServer(settings, logger, store, profiles, options...), nil
}

func newProfileClient(settings config.Config) (*profilehttp.Client, error) {
	return profilehttp.NewClient(profilehttp.Config{
		BaseURL:               settings.ProfileBaseURL,
		ClientTimeout:         settings.ProfileClientTimeout,
		DialTimeout:           settings.ProfileDialTimeout,
		ResponseHeaderTimeout: settings.ProfileResponseHeaderTimeout,
		MaxResponseBytes:      settings.ProfileMaxResponseBytes,
	})
}

func newServer(settings config.Config, logger *slog.Logger, store Storage, profiles *profilehttp.Client, options ...httpapi.Option) *http.Server {
	handler := httpapi.NewHandler(
		feed.NewService(store),
		reaction.NewService(store, profiles),
		block.NewService(store),
		profile.NewService(store),
		store,
		settings.CommandTimeout,
		logger,
		options...,
	)
	return &http.Server{
		Addr:              settings.AppAddress,
		Handler:           handler,
		ReadHeaderTimeout: settings.ReadHeaderTimeout,
		ReadTimeout:       settings.ReadHeaderTimeout + settings.RequestTimeout,
		WriteTimeout:      settings.WriteTimeout,
		IdleTimeout:       settings.IdleTimeout,
		MaxHeaderBytes:    settings.MaxHeaderBytes,
	}
}

func Run(ctx context.Context, settings config.Config, logger *slog.Logger) (result error) {
	if err := settings.Validate(); err != nil {
		return err
	}
	owned := resources{logger: logger}
	defer func() { result = owned.close(result) }()
	store, ranker, profiles, err := openServices(ctx, settings, &owned)
	if err != nil {
		return err
	}
	gate := newAdmission(settings.MaxActive, settings.MaxQueued, logger)
	observer := &monitor{
		probe: store.ProbeSchema, logger: logger, interval: settings.ProbeInterval,
		timeout: settings.ProbeTimeout, ttl: settings.ProbeTTL, threshold: settings.ReadySuccesses,
	}
	recommendations := recommendation.NewService(store, ranker, settings.FeatureWorkers, settings.RankingTimeout)
	server := newServer(settings, logger, store, profiles,
		httpapi.WithRecommendations(recommendations, settings.RequestTimeout),
		httpapi.WithRuntime(httpapi.Runtime{
			Budget: settings.RequestTimeout,
			Ready: func() error {
				if gate.isDraining() {
					return domainerrors.ErrDraining
				}
				return observer.ready(time.Now())
			},
			Acquire: gate.acquire,
		}),
	)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", settings.AppAddress)
	if err != nil {
		return fmt.Errorf("listen %s: %w", settings.AppAddress, err)
	}

	logger.Info("linkup listening", "address", listener.Addr())
	return serve(ctx, server, listener, settings.ShutdownTimeout, logger, startMonitor(ctx, gate, observer))
}

func openServices(ctx context.Context, settings config.Config, owned *resources) (*postgres.Store, *ranking.Client, *profilehttp.Client, error) {
	connectCtx, cancel := context.WithTimeout(ctx, settings.DatabaseConnectTimeout)
	defer cancel()
	pool, err := postgres.NewPool(connectCtx, postgres.Config{
		DatabaseURL: settings.DatabaseURL,
		MaxConns:    settings.DatabaseMaxConns,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	owned.add("postgres", func() error { pool.Close(); return nil })

	ranker, err := ranking.NewClient(settings.RankingAddress)
	if err != nil {
		return nil, nil, nil, err
	}
	owned.add("ranking", ranker.Close)
	profiles, err := newProfileClient(settings)
	if err != nil {
		return nil, nil, nil, err
	}
	owned.add("profile_http", func() error { profiles.Close(); return nil })
	return postgres.NewStore(pool), ranker, profiles, nil
}

type shutdownHooks struct {
	begin func()
	wait  func()
}

func startMonitor(ctx context.Context, gate *admission, observer *monitor) shutdownHooks {
	monitorCtx, stopMonitor := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		observer.run(monitorCtx)
	}()
	return shutdownHooks{
		begin: func() {
			gate.beginDrain()
			stopMonitor()
		},
		wait: func() {
			gate.pending.Wait()
			<-done
		},
	}
}

func serve(
	ctx context.Context,
	server *http.Server,
	listener net.Listener,
	shutdownTimeout time.Duration,
	logger *slog.Logger,
	hooks shutdownHooks,
) error {
	handlerCtx, cancelHandlers := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelHandlers()
	server.BaseContext = func(net.Listener) context.Context { return handlerCtx }
	serveResult := make(chan error, 1)
	go func() { serveResult <- server.Serve(listener) }()

	var serveErr error
	serverExited := false
	select {
	case serveErr = <-serveResult:
		serverExited = true
	case <-ctx.Done():
	}
	if hooks.begin != nil {
		hooks.begin()
	}
	logger.Info("drain started")
	shutdownErr := closeHTTP(ctx, server, shutdownTimeout, cancelHandlers, logger)
	if !serverExited {
		serveErr = <-serveResult
	}
	if hooks.wait != nil {
		hooks.wait()
	}
	logger.Info("active handlers finished")
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	return errors.Join(serveErr, shutdownErr)
}

func closeHTTP(ctx context.Context, server *http.Server, timeout time.Duration, cancelHandlers context.CancelFunc, logger *slog.Logger) error {
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("grace period expired; closing HTTP", "error", err)
		closeErr := server.Close()
		cancelHandlers()
		return errors.Join(fmt.Errorf("http shutdown: %w", err), closeErr)
	}
	return nil
}
