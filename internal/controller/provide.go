package controller

import (
	"log/slog"

	"github.com/1995parham/deities/internal/k8s"
	"github.com/1995parham/deities/internal/metrics"
	"github.com/1995parham/deities/internal/notify"
	"github.com/1995parham/deities/internal/registry"
	"github.com/1995parham/deities/internal/state"
)

func Provide(
	cfg Config,
	registryClient *registry.Client,
	k8sClient *k8s.Client,
	store *state.Store,
	notifier *notify.Notifier,
	m *metrics.Metrics,
	logger *slog.Logger,
) *Controller {
	return NewController(cfg, registryClient, k8sClient, store, notifier, m, logger)
}
