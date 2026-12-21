package controller

import (
	"time"

	"github.com/1995parham/deities/internal/registry"
)

// DefaultRolloutTimeout is how long Deities waits for a rollout it started.
const DefaultRolloutTimeout = 10 * time.Minute

// Discovery configures finding workloads from the cluster: any Deployment,
// StatefulSet or DaemonSet labelled deities.io/watch=true is watched, with its
// images read from its own pod template.
type Discovery struct {
	// Enabled turns discovery on. It is on by default; a service account that
	// may not list workloads simply discovers nothing.
	Enabled bool `json:"enabled" koanf:"enabled"`
	// Namespaces limits discovery; empty means every namespace.
	Namespaces []string `json:"namespaces" koanf:"namespaces" validate:"dive,k8s_label"`
}

// Config represents controller configuration.
//
// Registries, Images and Deployments may all be empty: a controller with
// nothing to watch is a valid "not configured yet" state, which is what the
// Helm chart ships by default. Anything that *is* present must be complete.
// The cross-field rule that every Images[].Registry resolves to a configured
// registry lives in internal/config, which owns the validator.
//
// Images and Deployments are the static way to say what to watch. Workloads
// found through Discovery are watched in addition to them.
type Config struct {
	CheckInterval time.Duration `json:"check_interval" koanf:"check_interval" validate:"required,gt=0"`
	// DryRun reports what would be restarted or updated, and does neither.
	DryRun bool `json:"dry_run" koanf:"dry_run"`
	// WaitRollout makes Deities follow each rollout it starts, and report it
	// when it does not complete.
	WaitRollout bool `json:"wait_rollout" koanf:"wait_rollout"`
	// RolloutTimeout bounds that wait; zero means DefaultRolloutTimeout.
	RolloutTimeout time.Duration `json:"rollout_timeout" koanf:"rollout_timeout" validate:"gte=0"`
	// Rollback reverts a tag update (deities.io/semver) whose rollout fails.
	// Restarts for a new digest of the same tag cannot be rolled back: the
	// previous image is no longer what the tag points to.
	Rollback    bool                `json:"rollback"    koanf:"rollback"`
	Discovery   Discovery           `json:"discovery"   koanf:"discovery"`
	Registries  []registry.Registry `json:"registries"  koanf:"registries"  validate:"dive"`
	Images      []registry.Image    `json:"images"      koanf:"images"      validate:"dive"`
	Deployments []Deployment        `json:"deployments" koanf:"deployments" validate:"dive"`
}

func (c Config) rolloutTimeout() time.Duration {
	if c.RolloutTimeout <= 0 {
		return DefaultRolloutTimeout
	}

	return c.RolloutTimeout
}
