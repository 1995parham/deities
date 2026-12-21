package config_test

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/1995parham/deities/internal/config"
	"github.com/1995parham/deities/internal/controller"
	"github.com/1995parham/deities/internal/k8s"
	"github.com/1995parham/deities/internal/logger"
	"github.com/1995parham/deities/internal/notify"
	"github.com/1995parham/deities/internal/registry"
	"github.com/1995parham/deities/internal/server"
	"github.com/1995parham/deities/internal/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
)

const (
	dockerHub = "https://registry-1.docker.io"
	nginx     = "nginx"
)

// valid returns a configuration that passes validation, so that each test case
// can break exactly one thing.
func valid() config.Config {
	return config.Config{
		Out: fx.Out{},
		Controller: controller.Config{
			CheckInterval:  5 * time.Minute,
			DryRun:         false,
			WaitRollout:    false,
			RolloutTimeout: 0,
			Rollback:       false,
			Discovery:      controller.Discovery{Enabled: false, Namespaces: nil},
			Registries:     []registry.Registry{{Name: dockerHub, Auth: nil}},
			Images:         []registry.Image{{Name: nginx, Registry: dockerHub, Tag: "latest"}},
			Deployments: []controller.Deployment{
				{Kind: "", Name: "nginx-deployment", Namespace: "default", Container: nginx, Image: nginx},
			},
		},
		K8s:    k8s.Config{Kubeconfig: ""},
		Logger: logger.Config{Level: "info"},
		Server: server.Config{Address: "", WebhookToken: ""},
		State:  state.Config{Backend: "", Path: "", Namespace: "", Name: ""},
		Notify: notify.Config{Channels: nil},
	}
}

func TestValidateAcceptsValidConfig(t *testing.T) {
	t.Parallel()

	require.NoError(t, valid().Validate())
}

// The Helm chart ships images: [] and deployments: [], so "nothing to watch"
// has to stay a valid state.
func TestValidateAcceptsDefaults(t *testing.T) {
	t.Parallel()

	require.NoError(t, config.Default().Validate())
}

type rejection struct {
	mutate func(cfg *config.Config)
	want   string
}

func rejections() map[string]rejection {
	out := settingsRejections()
	maps.Copy(out, registryRejections())
	maps.Copy(out, deploymentRejections())
	maps.Copy(out, notifyRejections())
	maps.Copy(out, stateRejections())

	return out
}

// settingsRejections break the scalar settings of the controller and the logger.
func settingsRejections() map[string]rejection {
	return map[string]rejection{
		"zero check interval": {
			mutate: func(cfg *config.Config) { cfg.Controller.CheckInterval = 0 },
			want:   "controller.check_interval: is required",
		},
		"negative check interval": {
			mutate: func(cfg *config.Config) { cfg.Controller.CheckInterval = -time.Minute },
			want:   "controller.check_interval: must be greater than 0",
		},
		"unknown log level": {
			mutate: func(cfg *config.Config) { cfg.Logger.Level = "verbose" },
			want:   "logger.level: must be one of [debug, info, warn, error]",
		},
		"negative rollout timeout": {
			mutate: func(cfg *config.Config) { cfg.Controller.RolloutTimeout = -time.Second },
			want:   "controller.rollout_timeout: must be at least 0",
		},
		"discovery namespace that kubernetes would reject": {
			mutate: func(cfg *config.Config) { cfg.Controller.Discovery.Namespaces = []string{"Prod"} },
			want:   "controller.discovery.namespaces[0]: must be a valid Kubernetes name",
		},
	}
}

// registryRejections break the registries and the images.
func registryRejections() map[string]rejection {
	return map[string]rejection{
		"image without a tag": {
			mutate: func(cfg *config.Config) { cfg.Controller.Images[0].Tag = "" },
			want:   "controller.images[0].tag: is required",
		},
		"image pointing at an unknown registry": {
			mutate: func(cfg *config.Config) { cfg.Controller.Images[0].Registry = "https://gcr.io" },
			want:   `controller.images[0].registry: refers to registry "https://gcr.io", which is not declared`,
		},
		"duplicate registry": {
			mutate: func(cfg *config.Config) {
				cfg.Controller.Registries = append(cfg.Controller.Registries, registry.Registry{
					Name: dockerHub,
					Auth: nil,
				})
			},
			want: "controller.registries[1].name: is declared more than once",
		},
		"registry auth without a password": {
			mutate: func(cfg *config.Config) {
				cfg.Controller.Registries[0].Auth = &registry.RegistryAuth{Username: "me", Password: ""}
			},
			want: "controller.registries[0].auth.password: is required",
		},
	}
}

// deploymentRejections break the deployments.
func deploymentRejections() map[string]rejection {
	return map[string]rejection{
		"duplicate deployment": {
			mutate: func(cfg *config.Config) {
				cfg.Controller.Deployments = append(cfg.Controller.Deployments, cfg.Controller.Deployments[0])
			},
			want: "controller.deployments[1].name: is declared more than once",
		},
		"namespace that kubernetes would reject": {
			mutate: func(cfg *config.Config) { cfg.Controller.Deployments[0].Namespace = "Production" },
			want:   "controller.deployments[0].namespace: must be a valid Kubernetes name",
		},
		"deployment without a container": {
			mutate: func(cfg *config.Config) { cfg.Controller.Deployments[0].Container = "" },
			want:   "controller.deployments[0].container: is required",
		},
		"unknown workload kind": {
			mutate: func(cfg *config.Config) { cfg.Controller.Deployments[0].Kind = "CronJob" },
			want:   "controller.deployments[0].kind: must be one of [Deployment, StatefulSet, DaemonSet]",
		},
	}
}

// notifyRejections break the notify section.
func notifyRejections() map[string]rejection {
	return map[string]rejection{
		"slack channel without a url": {
			mutate: func(cfg *config.Config) {
				cfg.Notify.Channels = []notify.Channel{
					{Type: notify.TypeSlack, URL: "", Token: "", ChatID: "", Events: nil},
				}
			},
			want: `notify.channels[0].url: is required for a channel of type "slack"`,
		},
		"telegram channel without a chat": {
			mutate: func(cfg *config.Config) {
				cfg.Notify.Channels = []notify.Channel{
					{Type: notify.TypeTelegram, URL: "", Token: "123:abc", ChatID: "", Events: nil},
				}
			},
			want: `notify.channels[0].chat_id: is required for a channel of type "telegram"`,
		},
		"unknown channel type": {
			mutate: func(cfg *config.Config) {
				cfg.Notify.Channels = []notify.Channel{
					{Type: "pager", URL: "https://example.com", Token: "", ChatID: "", Events: nil},
				}
			},
			want: "notify.channels[0].type: must be one of [slack, telegram, webhook]",
		},
		"unknown channel event": {
			mutate: func(cfg *config.Config) {
				cfg.Notify.Channels = []notify.Channel{
					{Type: notify.TypeWebhook, URL: "https://example.com", Token: "", ChatID: "", Events: []string{"boom"}},
				}
			},
			want: "notify.channels[0].events[0]: must be one of",
		},
	}
}

// stateRejections break the state section.
func stateRejections() map[string]rejection {
	return map[string]rejection{
		"file state without a path": {
			mutate: func(cfg *config.Config) {
				cfg.State = state.Config{Backend: state.BackendFile, Path: "", Namespace: "", Name: ""}
			},
			want: `state.path: is required when the state backend is "file"`,
		},
		"configmap state without a namespace": {
			mutate: func(cfg *config.Config) {
				cfg.State = state.Config{Backend: state.BackendConfigMap, Path: "", Namespace: "", Name: "deities-state"}
			},
			want: `state.namespace: is required when the state backend is "configmap"`,
		},
		"unknown state backend": {
			mutate: func(cfg *config.Config) {
				cfg.State = state.Config{Backend: "redis", Path: "", Namespace: "", Name: ""}
			},
			want: "state.backend: must be one of [memory, file, configmap]",
		},
	}
}

func TestValidateRejects(t *testing.T) {
	t.Parallel()

	for name, testCase := range rejections() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := valid()
			testCase.mutate(&cfg)

			err := cfg.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), testCase.want)
		})
	}
}

// Every violation is reported in one pass, so a single restart is enough to
// find them all.
func TestValidateReportsEveryViolationAtOnce(t *testing.T) {
	t.Parallel()

	cfg := valid()
	cfg.Controller.CheckInterval = 0
	cfg.Logger.Level = "verbose"
	cfg.Controller.Deployments[0].Name = ""

	var validationErr config.ValidationError

	err := cfg.Validate()
	require.ErrorAs(t, err, &validationErr)
	assert.Len(t, validationErr.Violations, 3)
}

// A zero check_interval used to reach time.NewTicker and panic at startup.
//
//nolint:paralleltest // Provide reads config.toml from the working directory.
func TestProvideRejectsZeroCheckInterval(t *testing.T) {
	tempDir := t.TempDir()

	require.NoError(t, os.WriteFile(
		filepath.Join(tempDir, "config.toml"),
		[]byte("[controller]\ncheck_interval = \"0s\"\n"),
		0o600,
	))

	t.Chdir(tempDir)

	_, err := config.Provide()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "controller.check_interval")
}

func TestValidateAcceptsTheNewSections(t *testing.T) {
	t.Parallel()

	cfg := valid()
	cfg.Controller.DryRun = true
	cfg.Controller.WaitRollout = true
	cfg.Controller.RolloutTimeout = 15 * time.Minute
	cfg.Controller.Discovery = controller.Discovery{Enabled: true, Namespaces: []string{"production", "staging"}}
	cfg.Controller.Deployments[0].Kind = "StatefulSet"
	cfg.Notify.Channels = []notify.Channel{
		{Type: notify.TypeSlack, URL: "${SLACK_URL}", Token: "", ChatID: "", Events: nil},
		{ //nolint:gosec // the token is an environment placeholder, not a secret.
			Type:   notify.TypeTelegram,
			URL:    "",
			Token:  "${TG_TOKEN}",
			ChatID: "-100",
			Events: []string{"rollout_failed", "rolled_back"},
		},
		{Type: notify.TypeWebhook, URL: "https://example.com/hook", Token: "", ChatID: "", Events: nil},
	}
	cfg.State = state.Config{
		Backend: state.BackendConfigMap, Path: "", Namespace: "deities-system", Name: "deities-state",
	}

	require.NoError(t, cfg.Validate())
}
