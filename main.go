package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/1995parham/deities/internal/config"
	"github.com/1995parham/deities/internal/controller"
	"github.com/1995parham/deities/internal/k8s"
	"github.com/1995parham/deities/internal/logger"
	"github.com/1995parham/deities/internal/logo"
	"github.com/1995parham/deities/internal/metrics"
	"github.com/1995parham/deities/internal/notify"
	"github.com/1995parham/deities/internal/registry"
	"github.com/1995parham/deities/internal/server"
	"github.com/1995parham/deities/internal/state"
	"github.com/pterm/pterm"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
)

func main() {
	logo.Print()

	// Load and validate the configuration before the dependency graph is built,
	// so that a bad config.toml reports its violations on their own instead of
	// buried inside an fx constructor trace.
	cfg, err := config.Provide()
	if err != nil {
		pterm.Error.Println(err)
		os.Exit(1)
	}

	fx.New(
		fx.Provide(func() config.Config { return cfg }),
		fx.Provide(logger.Provide),
		fx.Provide(registry.Provide),
		fx.Provide(k8s.Provide),
		fx.Provide(metrics.New),
		fx.Provide(provideStore),
		fx.Provide(provideNotifier),
		fx.Provide(controller.Provide),
		fx.Provide(provideServer),
		fx.WithLogger(func(logger *slog.Logger) fxevent.Logger {
			return &fxevent.SlogLogger{Logger: logger}
		}),
		fx.Invoke(run),
	).Run()
}

// provideStore picks where Deities keeps what it has seen and done.
func provideStore(cfg state.Config, k8sClient *k8s.Client) *state.Store {
	switch cfg.Backend {
	case state.BackendFile:
		return state.NewStore(state.File{Path: cfg.Path})
	case state.BackendConfigMap:
		return state.NewStore(k8sClient.ConfigMapBackend(cfg.Namespace, cfg.Name))
	default:
		return state.NewStore(state.Memory{})
	}
}

func provideNotifier(cfg notify.Config, logger *slog.Logger) (*notify.Notifier, error) {
	return notify.New(cfg, logger)
}

func provideServer(
	cfg server.Config,
	ctrl *controller.Controller,
	m *metrics.Metrics,
	logger *slog.Logger,
) *server.Server {
	return server.New(cfg, ctrl, m, logger)
}

func run(
	lc fx.Lifecycle,
	shutdowner fx.Shutdowner,
	ctrl *controller.Controller,
	srv *server.Server,
	logger *slog.Logger,
) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	lc.Append(
		fx.Hook{
			OnStart: func(startCtx context.Context) error {
				logger.Info("Starting Deities application")

				if srv.Enabled() {
					if err := srv.Start(startCtx); err != nil {
						cancel()

						return err
					}
				}

				go func() {
					defer close(done)

					if err := ctrl.Start(ctx); err != nil && !errors.Is(err, context.Canceled) {
						logger.Error("Controller error", slog.String("error", err.Error()))

						if shutdownErr := shutdowner.Shutdown(); shutdownErr != nil {
							logger.Error("Failed to shutdown", slog.String("error", shutdownErr.Error()))
						}
					}
				}()

				return nil
			},
			OnStop: func(stopCtx context.Context) error {
				cancel()

				// Let the controller save its state before the process exits.
				select {
				case <-done:
				case <-stopCtx.Done():
					logger.Warn("Controller did not stop in time")
				}

				if srv.Enabled() {
					if err := srv.Shutdown(stopCtx); err != nil {
						logger.Error("HTTP server did not stop cleanly", slog.String("error", err.Error()))
					}
				}

				logger.Info("Deities stopped gracefully")

				return nil
			},
		},
	)
}
