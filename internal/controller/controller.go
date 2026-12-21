package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/1995parham/deities/internal/dockerconfig"
	"github.com/1995parham/deities/internal/imageref"
	"github.com/1995parham/deities/internal/k8s"
	"github.com/1995parham/deities/internal/metrics"
	"github.com/1995parham/deities/internal/notify"
	"github.com/1995parham/deities/internal/policy"
	"github.com/1995parham/deities/internal/registry"
	"github.com/1995parham/deities/internal/semver"
	"github.com/1995parham/deities/internal/state"
	"github.com/google/go-containerregistry/pkg/authn"
	corev1 "k8s.io/api/core/v1"
)

const (
	// maxConcurrentChecks bounds how many registries are queried at once.
	maxConcurrentChecks = 8
	// triggerQueue is how many webhook-triggered checks may wait.
	triggerQueue = 16
	// flushTimeout bounds the final save of the state on shutdown.
	flushTimeout = 5 * time.Second
)

type RegistryNotFoundError struct {
	image    string
	registry string
}

func (err RegistryNotFoundError) Error() string {
	return fmt.Sprintf("registry configuration not found for image %s (registry: %s)", err.image, err.registry)
}

// Deployment identifies a single container of a single Kubernetes workload
// that should be restarted when Image gains a new digest. Despite the name it
// may be a StatefulSet or DaemonSet; see Kind.
type Deployment struct {
	// Kind is "Deployment" (the default), "StatefulSet" or "DaemonSet".
	Kind      string `json:"kind"      koanf:"kind"      validate:"omitempty,oneof=Deployment StatefulSet DaemonSet"`
	Name      string `json:"name"      koanf:"name"      validate:"required,k8s_subdomain"`
	Namespace string `json:"namespace" koanf:"namespace" validate:"required,k8s_label"`
	Container string `json:"container" koanf:"container" validate:"required,k8s_label"`
	Image     string `json:"image"     koanf:"image"     validate:"required"`
}

// Cluster is what the controller needs from Kubernetes. *k8s.Client implements
// it; tests use a fake.
type Cluster interface {
	ListWatched(ctx context.Context, namespaces []string, labelKey string) ([]k8s.Workload, error)
	Get(ctx context.Context, ref k8s.Ref) (k8s.Workload, error)
	ReadyImageIDs(ctx context.Context, workload k8s.Workload, container string) ([]string, error)
	RolloutRestart(ctx context.Context, ref k8s.Ref) error
	SetContainerImage(ctx context.Context, ref k8s.Ref, container, image string) error
	RolloutStatus(ctx context.Context, ref k8s.Ref) (bool, string, error)
	WaitRollout(ctx context.Context, ref k8s.Ref, timeout time.Duration) error
	PullSecretAuth(
		ctx context.Context, namespace string, secretNames []string, registryHost string,
	) (dockerconfig.Credentials, bool, error)
}

// Registries is what the controller needs from the container registries.
// *registry.Client implements it; tests use a fake.
type Registries interface {
	Digest(ctx context.Context, ref imageref.Ref, auth authn.Authenticator) (string, error)
	Tags(ctx context.Context, ref imageref.Ref, auth authn.Authenticator) ([]string, error)
	AuthFor(reg *registry.Registry) authn.Authenticator
}

// target is one container of one workload whose image is being tracked.
type target struct {
	workload  k8s.Ref
	container string
	// image is the image being tracked: the one in the workload's pod
	// template for discovered workloads, the configured one for static ones.
	image imageref.Ref
	// spec is the image exactly as written in the pod template, empty for
	// static targets; it is what a tag update edits.
	spec string
	auth authn.Authenticator
	opts policy.Options
}

func (t target) key() string {
	return t.workload.String() + "/" + t.container
}

type Controller struct {
	config     Config
	registries Registries
	cluster    Cluster
	store      *state.Store
	notifier   *notify.Notifier
	metrics    *metrics.Metrics
	logger     *slog.Logger

	registryByName map[string]*registry.Registry
	registryByHost map[string]*registry.Registry

	triggers chan string
	ready    atomic.Bool

	mu       sync.Mutex
	watching map[string]struct{}
	watchers sync.WaitGroup
}

func NewController(
	cfg Config,
	registries Registries,
	cluster Cluster,
	store *state.Store,
	notifier *notify.Notifier,
	m *metrics.Metrics,
	logger *slog.Logger,
) *Controller {
	registryByName := make(map[string]*registry.Registry, len(cfg.Registries))
	registryByHost := make(map[string]*registry.Registry, len(cfg.Registries))

	for i := range cfg.Registries {
		registryByName[cfg.Registries[i].Name] = &cfg.Registries[i]
		registryByHost[cfg.Registries[i].Host()] = &cfg.Registries[i]
	}

	if store == nil {
		store = state.NewStore(nil)
	}

	if m == nil {
		m = metrics.New()
	}

	return &Controller{
		config:         cfg,
		registries:     registries,
		cluster:        cluster,
		store:          store,
		notifier:       notifier,
		metrics:        m,
		logger:         logger,
		registryByName: registryByName,
		registryByHost: registryByHost,
		triggers:       make(chan string, triggerQueue),
		ready:          atomic.Bool{},
		mu:             sync.Mutex{},
		watching:       make(map[string]struct{}),
		watchers:       sync.WaitGroup{},
	}
}

// Metrics returns the metrics the controller records into.
func (c *Controller) Metrics() *metrics.Metrics { return c.metrics }

// Ready reports whether the first check cycle has completed.
func (c *Controller) Ready() bool { return c.ready.Load() }

// Trigger asks for an immediate check of the images in repository ("" means
// all of them). It never blocks: when the queue is full a check is already
// waiting, and it returns false.
func (c *Controller) Trigger(repository string) bool {
	select {
	case c.triggers <- repository:
		return true
	default:
		return false
	}
}

func (c *Controller) Start(ctx context.Context) error {
	c.logger.Info("Starting Deities controller...",
		slog.Bool("discovery", c.config.Discovery.Enabled),
		slog.Bool("dry_run", c.config.DryRun),
		slog.Bool("wait_rollout", c.config.WaitRollout),
	)

	if err := c.store.Load(ctx); err != nil {
		// Running without memory is better than not running: the worst case
		// is one redundant restart check.
		c.logger.Warn("Could not load saved state, starting fresh", slog.String("error", err.Error()))
	}

	c.checkAndUpdate(ctx, "")

	ticker := time.NewTicker(c.config.CheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			c.logger.Info("Controller stopping...")
			c.watchers.Wait()

			// ctx is already cancelled; the final save must not be.
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushTimeout)
			if err := c.store.Flush(flushCtx); err != nil {
				c.logger.Error("Could not save state", slog.String("error", err.Error()))
			}

			cancel()
			c.notifier.Wait()

			return ctx.Err()
		case <-ticker.C:
			c.checkAndUpdate(ctx, "")
		case repository := <-c.triggers:
			c.logger.Info("Check requested by webhook", slog.String("repository", repository))
			c.checkAndUpdate(ctx, repository)
		}
	}
}

// checkAndUpdate runs one cycle over every target whose repository matches
// filter ("" matches all).
func (c *Controller) checkAndUpdate(ctx context.Context, filter string) {
	started := time.Now()

	c.logger.Info("Checking for image updates...")

	targets := c.collectTargets(ctx)
	c.metrics.Watched.Set(float64(len(targets)))

	matching := make([]target, 0, len(targets))

	for _, t := range targets {
		if t.image.Matches(filter) {
			matching = append(matching, t)
		}
	}

	matching = c.resolveTags(ctx, matching)

	order, groups := groupByImage(matching)
	failures := c.checkGroups(ctx, order, groups)

	if err := c.store.Flush(ctx); err != nil {
		c.logger.Error("Could not save state", slog.String("error", err.Error()))
	}

	result := "ok"
	if failures > 0 {
		result = "error"
	}

	c.metrics.Checks.Inc(result)
	c.metrics.CheckDuration.Observe(time.Since(started).Seconds())
	c.metrics.LastCheck.Set(float64(time.Now().Unix()))
	c.ready.Store(true)
}

// groupByImage groups targets by the image they track, and returns the image
// keys in the order they first appear.
func groupByImage(targets []target) ([]string, map[string][]target) {
	groups := make(map[string][]target)

	var order []string

	for _, t := range targets {
		key := t.image.Key()
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}

		groups[key] = append(groups[key], t)
	}

	return order, groups
}

// checkGroups checks every image in order, at most maxConcurrentChecks at a
// time, and returns how many checks failed.
func (c *Controller) checkGroups(ctx context.Context, order []string, groups map[string][]target) int64 {
	var (
		wg       sync.WaitGroup
		failures atomic.Int64
		slots    = make(chan struct{}, maxConcurrentChecks)
	)

	for _, key := range order {
		wg.Add(1)

		slots <- struct{}{}

		go func(key string, group []target) {
			defer wg.Done()
			defer func() { <-slots }()

			if err := c.checkImage(ctx, key, group); err != nil {
				failures.Add(1)
				c.logger.Error("Error checking image",
					slog.String("image", key),
					slog.String("error", err.Error()),
				)
			}
		}(key, groups[key])
	}

	wg.Wait()

	return failures.Load()
}

// pullAuthCache remembers, for one cycle, what each namespace's pull secrets
// yielded for each registry, so that fifty workloads sharing a secret cost one
// API call.
type pullAuthCache map[string]authn.Authenticator

// collectTargets gathers what to watch: the statically configured images
// first, then the workloads found in the cluster. A container that is both
// configured and discovered is watched once, as configured.
func (c *Controller) collectTargets(ctx context.Context) []target {
	targets := c.staticTargets()

	if !c.config.Discovery.Enabled {
		return targets
	}

	seen := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		seen[t.key()] = struct{}{}
	}

	workloads, err := c.cluster.ListWatched(ctx, c.config.Discovery.Namespaces, policy.LabelWatch)
	if err != nil {
		c.logger.Error("Discovery failed", slog.String("error", err.Error()))

		return targets
	}

	cache := pullAuthCache{}

	for _, workload := range workloads {
		for _, t := range c.workloadTargets(ctx, workload, cache) {
			if _, duplicate := seen[t.key()]; duplicate {
				continue
			}

			seen[t.key()] = struct{}{}
			targets = append(targets, t)
		}
	}

	return targets
}

// workloadTargets builds a target for every container of a discovered workload
// that its annotations watch.
func (c *Controller) workloadTargets(ctx context.Context, workload k8s.Workload, cache pullAuthCache) []target {
	opts, err := policy.Parse(workload.Annotations)
	if err != nil {
		c.logger.Warn("Ignoring workload with invalid annotations",
			slog.String("workload", workload.String()),
			slog.String("error", err.Error()),
		)

		return nil
	}

	c.warnUnknownContainers(workload, opts)

	var targets []target

	for _, container := range workload.Containers {
		if !opts.Watches(container.Name) {
			continue
		}

		ref, err := imageref.Parse(container.Image)
		if err != nil {
			c.logger.Warn("Ignoring container with unparseable image",
				slog.String("workload", workload.String()),
				slog.String("container", container.Name),
				slog.String("image", container.Image),
			)

			continue
		}

		if ref.Digest != "" {
			c.logger.Debug("Ignoring container pinned to a digest",
				slog.String("workload", workload.String()),
				slog.String("container", container.Name),
			)

			continue
		}

		targets = append(targets, target{
			workload:  workload.Ref,
			container: container.Name,
			image:     ref,
			spec:      container.Image,
			auth:      c.authFor(ctx, workload, ref, cache),
			opts:      opts,
		})
	}

	return targets
}

func (c *Controller) warnUnknownContainers(workload k8s.Workload, opts policy.Options) {
	for _, name := range opts.Containers {
		if _, err := workload.Container(name); err != nil {
			c.logger.Warn("Annotation names a container the workload does not have",
				slog.String("workload", workload.String()),
				slog.String("container", name),
			)
		}
	}
}

// staticTargets builds a target for every configured (image, deployment) pair
// that refers to the same repository.
func (c *Controller) staticTargets() []target {
	var targets []target

	for i := range c.config.Images {
		img := &c.config.Images[i]

		reg, exists := c.registryByName[img.Registry]
		if !exists {
			c.logger.Error("Error checking image",
				slog.String("image", img.Name),
				slog.String("tag", img.Tag),
				slog.String("error", RegistryNotFoundError{img.Name, img.Registry}.Error()),
			)

			continue
		}

		ref := img.Ref(reg)

		for _, deployment := range c.config.Deployments {
			configured, err := imageref.Parse(deployment.Image)
			if err != nil || configured.Name() != ref.Name() {
				continue
			}

			kind, err := k8s.ParseKind(deployment.Kind)
			if err != nil {
				c.logger.Error("Ignoring workload", slog.String("error", err.Error()))

				continue
			}

			targets = append(targets, target{
				workload:  k8s.Ref{Kind: kind, Namespace: deployment.Namespace, Name: deployment.Name},
				container: deployment.Container,
				image:     ref,
				spec:      "",
				auth:      c.registries.AuthFor(reg),
				opts:      policy.Options{}, //nolint:exhaustruct_v5 // zero value: watch as configured.
			})
		}
	}

	return targets
}

// authFor picks the credentials for a discovered image: the registry's entry in
// config.toml if it has credentials, else the workload's own imagePullSecrets,
// else anonymous access.
func (c *Controller) authFor(
	ctx context.Context,
	workload k8s.Workload,
	ref imageref.Ref,
	cache pullAuthCache,
) authn.Authenticator {
	if reg, configured := c.registryByHost[ref.Registry]; configured && reg.Auth != nil {
		return c.registries.AuthFor(reg)
	}

	if len(workload.PullSecrets) == 0 {
		return authn.Anonymous
	}

	cacheKey := workload.Namespace + "|" + strings.Join(workload.PullSecrets, ",") + "|" + ref.Registry
	if auth, cached := cache[cacheKey]; cached {
		return auth
	}

	auth := authn.Anonymous

	creds, found, err := c.cluster.PullSecretAuth(ctx, workload.Namespace, workload.PullSecrets, ref.Registry)

	switch {
	case err != nil:
		c.logger.Warn("Could not read imagePullSecrets, trying anonymously",
			slog.String("workload", workload.String()),
			slog.String("error", err.Error()),
		)
	case found:
		auth = registry.AuthFromCredentials(creds)
	}

	cache[cacheKey] = auth

	return auth
}

// resolveTags moves workloads that track tags (deities.io/semver or
// deities.io/tag-pattern) to the newest matching tag. Targets that were moved
// are dropped from the result, because their new rollout makes the digest check
// pointless this cycle; everything else is returned for the digest check.
func (c *Controller) resolveTags(ctx context.Context, targets []target) []target {
	type listing struct {
		tags []string
		err  error
	}

	listings := map[string]listing{}
	kept := make([]target, 0, len(targets))

	for _, t := range targets {
		if !t.opts.TracksTags() {
			kept = append(kept, t)

			continue
		}

		cacheKey := t.image.Name() + "|" + t.workload.Namespace

		found, cached := listings[cacheKey]
		if !cached {
			found.tags, found.err = c.registries.Tags(ctx, t.image, t.auth)
			listings[cacheKey] = found
		}

		if found.err != nil {
			c.metrics.RegistryErrors.Inc(t.image.Registry)
			c.logger.Error("Could not list tags",
				slog.String("image", t.image.Name()),
				slog.String("error", found.err.Error()),
			)

			kept = append(kept, t)

			continue
		}

		best, ok := semver.Latest(found.tags, t.opts.Semver, t.opts.TagPattern, c.store.RejectedTags(t.key()))
		if !ok {
			c.logger.Debug("No tag matches", slog.String("container", t.key()))

			kept = append(kept, t)

			continue
		}

		if best == t.image.Tag || !semver.Newer(t.image.Tag, best) {
			kept = append(kept, t)

			continue
		}

		if !c.updateTag(ctx, t, best) {
			kept = append(kept, t)
		}
	}

	return kept
}

// updateTag points the container at newTag. It reports whether the workload
// was changed (a dry run changes nothing).
func (c *Controller) updateTag(ctx context.Context, t target, newTag string) bool {
	dryRun := policy.Resolve(t.opts.DryRun, c.config.DryRun)

	event := c.event(notify.TagUpdated, t, dryRun)
	event.From, event.To = t.image.Tag, newTag

	logAttrs := []any{
		slog.String("workload", t.workload.String()),
		slog.String("container", t.container),
		slog.String("from", t.image.Tag),
		slog.String("to", newTag),
	}

	if dryRun {
		c.logger.Info("Would update image tag (dry run)", logAttrs...)
		c.notifier.Notify(ctx, event)

		return false
	}

	newImage := imageref.ReplaceTag(t.spec, newTag)

	if err := c.cluster.SetContainerImage(ctx, t.workload, t.container, newImage); err != nil {
		c.logger.Error("Failed to update image tag", append(logAttrs, slog.String("error", err.Error()))...)

		event.Type, event.Detail = notify.Failed, err.Error()
		c.notifier.Notify(ctx, event)

		return false
	}

	c.logger.Info("Updated image tag", logAttrs...)
	c.metrics.TagUpdates.Inc(string(t.workload.Kind), t.workload.Namespace, t.workload.Name)
	c.notifier.Notify(ctx, event)

	if c.config.WaitRollout {
		c.watchRollout(ctx, t, &rollback{previousImage: t.spec, oldTag: t.image.Tag, newTag: newTag})
	}

	return true
}

// rollback says how to undo a tag update whose rollout fails.
type rollback struct {
	previousImage string
	oldTag        string
	newTag        string
}

// checkImage fetches the digest of one image and syncs every target that
// tracks it.
func (c *Controller) checkImage(ctx context.Context, imageKey string, group []target) error {
	var (
		digest string
		err    error
	)

	// The digest is the same whoever asks, but one workload's pull secret may
	// work where another's does not, so try each in turn.
	for _, t := range group {
		digest, err = c.registries.Digest(ctx, t.image, t.auth)
		if err == nil {
			break
		}
	}

	if err != nil {
		c.metrics.RegistryErrors.Inc(group[0].image.Registry)

		return fmt.Errorf("failed to get digest for %s: %w", imageKey, err)
	}

	previous, seen := c.store.Digest(imageKey)

	switch {
	case !seen:
		c.logger.Info("Initial digest for image",
			slog.String("image", imageKey),
			slog.String("digest", digest),
		)
	case previous != digest:
		c.logger.Info("Digest changed for image",
			slog.String("image", imageKey),
			slog.String("old_digest", previous),
			slog.String("new_digest", digest),
		)
	default:
		c.logger.Debug("No change for image",
			slog.String("image", imageKey),
			slog.String("digest", digest),
		)
	}

	c.store.SetDigest(imageKey, digest)

	// Every cycle, not only when the digest moved: syncTarget is cheap and
	// idempotent, and it is what notices a pod that came up stale, a workload
	// that was not ready last time, or one that was just discovered.
	for _, t := range group {
		c.syncTarget(ctx, t, digest)
	}

	return nil
}

func (c *Controller) syncTarget(ctx context.Context, t target, registryDigest string) {
	key := t.key()

	if acted, ok := c.store.Acted(key); ok && acted == registryDigest {
		c.logger.Debug("Already restarted for this digest", slog.String("container", key))

		return
	}

	workload, err := c.cluster.Get(ctx, t.workload)
	if err != nil {
		c.logger.Warn("Skipping workload", slog.String("workload", t.workload.String()), slog.String("reason", err.Error()))

		return
	}

	container, err := workload.Container(t.container)
	if err != nil {
		c.logger.Warn("Skipping workload", slog.String("workload", t.workload.String()), slog.String("reason", err.Error()))

		return
	}

	if !c.pullsAlways(t, container.ImagePullPolicy) || !c.rolloutSettled(ctx, t) {
		return
	}

	imageIDs, err := c.cluster.ReadyImageIDs(ctx, workload, t.container)
	if err != nil {
		c.logger.Warn("Skipping deployment check, no ready pods available",
			slog.String("namespace", t.workload.Namespace),
			slog.String("deployment", t.workload.Name),
			slog.String("reason", err.Error()),
		)

		return
	}

	if allRun(imageIDs, registryDigest) {
		c.logger.Debug("Workload already running latest digest",
			slog.String("workload", t.workload.String()),
			slog.String("digest", registryDigest),
		)

		return
	}

	c.restart(ctx, t, imageIDs[0], registryDigest)
}

// pullsAlways reports whether a restart pulls the image again, which needs the
// imagePullPolicy Always, and logs why the target is skipped when it does not.
func (c *Controller) pullsAlways(t target, pullPolicy corev1.PullPolicy) bool {
	if pullPolicy == corev1.PullAlways {
		return true
	}

	// Restarting would just start the cached image again, every cycle.
	if t.opts.TracksTags() {
		c.logger.Debug("Not checking digest, imagePullPolicy is not Always", slog.String("container", t.key()))
	} else {
		c.logger.Warn("Skipping workload",
			slog.String("workload", t.workload.String()),
			slog.String("container", t.container),
			slog.String("reason", k8s.ErrImagePullPolicyNotAlways.Error()),
		)
	}

	return false
}

// rolloutSettled reports whether the workload may be restarted: no rollout is in
// progress. A failed rollout does not block a restart, because a new digest is
// how a fix for the failed image arrives; only the rollout of the same digest is
// not repeated, and syncTarget checks that before.
func (c *Controller) rolloutSettled(ctx context.Context, t target) bool {
	done, message, err := c.cluster.RolloutStatus(ctx, t.workload)

	switch {
	case errors.Is(err, k8s.ErrRolloutFailed):
		c.logger.Warn("The last rollout failed, checking the digest anyway",
			slog.String("workload", t.workload.String()),
			slog.String("reason", err.Error()),
		)

		return true
	case err != nil:
		c.logger.Warn("Skipping workload, its rollout status is unavailable",
			slog.String("workload", t.workload.String()),
			slog.String("reason", err.Error()),
		)

		return false
	case !done:
		c.logger.Debug("Skipping workload, a rollout is in progress",
			slog.String("workload", t.workload.String()),
			slog.String("status", message),
		)

		return false
	default:
		return true
	}
}

func (c *Controller) restart(ctx context.Context, t target, runningImageID, registryDigest string) {
	dryRun := policy.Resolve(t.opts.DryRun, c.config.DryRun)

	event := c.event(notify.Restarted, t, dryRun)
	event.From, event.To = digestOf(runningImageID), registryDigest

	logAttrs := []any{
		slog.String("namespace", t.workload.Namespace),
		slog.String("deployment", t.workload.Name),
		slog.String("kind", string(t.workload.Kind)),
		slog.String("current_image_id", runningImageID),
		slog.String("registry_digest", registryDigest),
	}

	if dryRun {
		c.logger.Info("Running image digest differs from registry, would restart (dry run)", logAttrs...)
		c.notifier.Notify(ctx, event)

		return
	}

	c.logger.Info("Running image digest differs from registry, triggering restart", logAttrs...)

	if err := c.cluster.RolloutRestart(ctx, t.workload); err != nil {
		c.logger.Error("Failed to restart deployment", append(logAttrs, slog.String("error", err.Error()))...)

		event.Type, event.Detail = notify.Failed, err.Error()
		c.notifier.Notify(ctx, event)

		return
	}

	// Remember it before waiting, so that a rollout that never completes does
	// not make the next cycle restart the same thing again.
	c.store.SetActed(t.key(), registryDigest)
	c.metrics.Restarts.Inc(string(t.workload.Kind), t.workload.Namespace, t.workload.Name)
	c.logger.Info("Successfully restarted deployment",
		slog.String("namespace", t.workload.Namespace),
		slog.String("deployment", t.workload.Name),
	)
	c.notifier.Notify(ctx, event)

	if c.config.WaitRollout {
		c.watchRollout(ctx, t, nil)
	}
}

// watchRollout follows a rollout in the background and reports how it ends.
// With a rollback plan, a failed rollout also reverts the tag update.
func (c *Controller) watchRollout(ctx context.Context, t target, plan *rollback) {
	key := t.key()

	c.mu.Lock()

	if _, already := c.watching[key]; already {
		c.mu.Unlock()

		return
	}

	c.watching[key] = struct{}{}
	c.mu.Unlock()

	c.watchers.Go(func() {
		defer func() {
			c.mu.Lock()
			delete(c.watching, key)
			c.mu.Unlock()
		}()

		err := c.cluster.WaitRollout(ctx, t.workload, c.config.rolloutTimeout())

		switch {
		case err == nil:
			c.metrics.Rollouts.Inc("succeeded")
			c.logger.Info("Rollout completed", slog.String("workload", t.workload.String()))
			c.notifier.Notify(ctx, c.event(notify.RolloutSucceeded, t, false))
		case ctx.Err() != nil:
			// Deities is shutting down; the rollout continues without it.
		default:
			c.rolloutFailed(ctx, t, plan, err)
		}
	})
}

func (c *Controller) rolloutFailed(ctx context.Context, t target, plan *rollback, cause error) {
	c.metrics.Rollouts.Inc("failed")
	c.logger.Error("Rollout failed",
		slog.String("workload", t.workload.String()),
		slog.String("error", cause.Error()),
	)

	event := c.event(notify.RolloutFailed, t, false)
	event.Detail = cause.Error()
	c.notifier.Notify(ctx, event)

	if plan == nil || !errors.Is(cause, k8s.ErrRolloutFailed) || !policy.Resolve(t.opts.Rollback, c.config.Rollback) {
		return
	}

	// Never pick the tag that just failed again.
	c.store.Reject(t.key(), plan.newTag)

	if err := c.cluster.SetContainerImage(ctx, t.workload, t.container, plan.previousImage); err != nil {
		c.logger.Error("Rollback failed",
			slog.String("workload", t.workload.String()),
			slog.String("error", err.Error()),
		)

		failure := c.event(notify.Failed, t, false)
		failure.Detail = "rollback: " + err.Error()
		c.notifier.Notify(ctx, failure)

		return
	}

	c.metrics.Rollbacks.Inc(string(t.workload.Kind), t.workload.Namespace, t.workload.Name)
	c.logger.Warn("Rolled back to previous image",
		slog.String("workload", t.workload.String()),
		slog.String("image", plan.previousImage),
	)

	rolledBack := c.event(notify.RolledBack, t, false)
	rolledBack.From, rolledBack.To = plan.newTag, plan.oldTag
	c.notifier.Notify(ctx, rolledBack)
}

func (c *Controller) event(kind notify.EventType, t target, dryRun bool) notify.Event {
	return notify.Event{
		Type:      kind,
		Kind:      string(t.workload.Kind),
		Namespace: t.workload.Namespace,
		Workload:  t.workload.Name,
		Container: t.container,
		Image:     t.image.Spec(),
		From:      "",
		To:        "",
		Detail:    "",
		DryRun:    dryRun,
		Time:      time.Time{},
	}
}

// allRun reports whether every pod's image ID ends in the digest.
func allRun(imageIDs []string, digest string) bool {
	for _, imageID := range imageIDs {
		if !strings.HasSuffix(imageID, digest) {
			return false
		}
	}

	return len(imageIDs) > 0
}

// digestOf extracts the digest from an image ID such as
// "docker.io/library/nginx@sha256:abc"; IDs without one are returned as they are.
func digestOf(imageID string) string {
	if _, digest, found := strings.Cut(imageID, "@"); found {
		return digest
	}

	return imageID
}
