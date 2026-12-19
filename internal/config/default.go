package config

import (
	"time"

	"go.uber.org/fx"

	"github.com/1995parham/deities/internal/controller"
	"github.com/1995parham/deities/internal/k8s"
	"github.com/1995parham/deities/internal/logger"
	"github.com/1995parham/deities/internal/notify"
	"github.com/1995parham/deities/internal/registry"
	"github.com/1995parham/deities/internal/server"
	"github.com/1995parham/deities/internal/state"
)

const (
	defaultCheckIntervalMinutes = 5
	defaultServerAddress        = ":8080"
	defaultStateName            = "deities-state"
)

// Default return default configuration.
func Default() Config {
	return Config{
		Out: fx.Out{},
		Controller: controller.Config{
			CheckInterval:  defaultCheckIntervalMinutes * time.Minute,
			DryRun:         false,
			WaitRollout:    true,
			RolloutTimeout: controller.DefaultRolloutTimeout,
			Rollback:       false,
			Discovery:      controller.Discovery{Enabled: true, Namespaces: []string{}},
			Registries:     []registry.Registry{},
			Images:         []registry.Image{},
			Deployments:    []controller.Deployment{},
		},
		K8s: k8s.Config{
			Kubeconfig: "",
		},
		Logger: logger.Config{
			Level: "info",
		},
		Server: server.Config{
			Address:      defaultServerAddress,
			WebhookToken: "",
		},
		State: state.Config{
			Backend:   state.BackendMemory,
			Path:      "",
			Namespace: "",
			Name:      defaultStateName,
		},
		Notify: notify.Config{
			Channels: []notify.Channel{},
		},
	}
}
