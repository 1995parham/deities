package controller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/1995parham/deities/internal/dockerconfig"
	"github.com/1995parham/deities/internal/imageref"
	"github.com/1995parham/deities/internal/k8s"
	"github.com/1995parham/deities/internal/metrics"
	"github.com/1995parham/deities/internal/notify"
	"github.com/1995parham/deities/internal/policy"
	"github.com/1995parham/deities/internal/registry"
	"github.com/1995parham/deities/internal/state"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
)

const (
	dockerHub = "https://registry-1.docker.io"
	oldDigest = "sha256:0ld"
	newDigest = "sha256:n3w"

	testNamespace = "default"
	latestTag     = "latest"
	redisName     = "redis"
	appContainer  = "app"
	v120          = "1.2.0"
	v130          = "1.3.0"
	nginxName     = "nginx"
)

var (
	errNotFound     = errors.New("not found")
	errNoSuchImage  = errors.New("no such image")
	errRegistryDown = errors.New("registry is down")
)

// fakeCluster is an in-memory Cluster. Pods are described directly by the
// image IDs they report.
type fakeCluster struct {
	mu sync.Mutex

	workloads map[k8s.Ref]k8s.Workload
	imageIDs  map[string][]string // "<ref>/<container>" -> ready pods' image IDs
	inFlight  map[k8s.Ref]bool    // rollout not finished
	failed    map[k8s.Ref]bool    // last rollout failed
	waitErr   error
	pullAuth  map[string]dockerconfig.Credentials // registry host -> credentials

	gets      []k8s.Ref
	restarts  []k8s.Ref
	setImages []string // "<ref>/<container>=<image>"
}

func newFakeCluster() *fakeCluster {
	return &fakeCluster{
		mu:        sync.Mutex{},
		workloads: map[k8s.Ref]k8s.Workload{},
		imageIDs:  map[string][]string{},
		inFlight:  map[k8s.Ref]bool{},
		failed:    map[k8s.Ref]bool{},
		waitErr:   nil,
		pullAuth:  map[string]dockerconfig.Credentials{},
		gets:      nil,
		restarts:  nil,
		setImages: nil,
	}
}

func (f *fakeCluster) ListWatched(_ context.Context, _ []string, _ string) ([]k8s.Workload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []k8s.Workload

	for _, workload := range f.workloads {
		if policy.IsWatched(workload.Labels) {
			out = append(out, workload)
		}
	}

	return out, nil
}

func (f *fakeCluster) Get(_ context.Context, ref k8s.Ref) (k8s.Workload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.gets = append(f.gets, ref)

	workload, ok := f.workloads[ref]
	if !ok {
		return k8s.Workload{}, fmt.Errorf("%s %w", ref, errNotFound)
	}

	return workload, nil
}

func (f *fakeCluster) ReadyImageIDs(_ context.Context, workload k8s.Workload, container string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	ids := f.imageIDs[workload.String()+"/"+container]
	if len(ids) == 0 {
		return nil, k8s.ContainerNotFoundError{Container: container, Namespace: workload.Namespace, Name: workload.Name}
	}

	return ids, nil
}

func (f *fakeCluster) RolloutRestart(_ context.Context, ref k8s.Ref) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.restarts = append(f.restarts, ref)

	return nil
}

func (f *fakeCluster) SetContainerImage(_ context.Context, ref k8s.Ref, container, image string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.setImages = append(f.setImages, fmt.Sprintf("%s/%s=%s", ref, container, image))

	return nil
}

func (f *fakeCluster) RolloutStatus(_ context.Context, ref k8s.Ref) (bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.failed[ref] {
		return false, "", fmt.Errorf("%w: progress deadline exceeded", k8s.ErrRolloutFailed)
	}

	if f.inFlight[ref] {
		return false, "1 of 3 replicas updated", nil
	}

	return true, "complete", nil
}

func (f *fakeCluster) WaitRollout(context.Context, k8s.Ref, time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.waitErr
}

func (f *fakeCluster) PullSecretAuth(
	_ context.Context, _ string, _ []string, registryHost string,
) (dockerconfig.Credentials, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	creds, ok := f.pullAuth[registryHost]

	return creds, ok, nil
}

// add registers a workload with one container per (name, image, policy) and
// the image IDs its ready pods report for the first container.
func (f *fakeCluster) add(
	kind k8s.Kind, namespace, name string,
	labels, annotations map[string]string,
	containers []corev1.Container,
	runningImageIDs ...string,
) k8s.Ref {
	ref := k8s.Ref{Kind: kind, Namespace: namespace, Name: name}

	f.workloads[ref] = k8s.Workload{
		Ref:         ref,
		Labels:      labels,
		Annotations: annotations,
		Selector:    nil,
		Containers:  containers,
		PullSecrets: nil,
	}

	f.imageIDs[ref.String()+"/"+containers[0].Name] = runningImageIDs

	return ref
}

func (f *fakeCluster) restartCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.restarts)
}

// fakeRegistries serves digests and tags from maps and records the calls.
type fakeRegistries struct {
	mu sync.Mutex

	digests map[string]string   // imageref.Ref.Key() -> digest
	tags    map[string][]string // imageref.Ref.Name() -> tags
	failing map[string]error    // imageref.Ref.Key() -> error

	digestCalls []string
	auths       map[string]authn.Authenticator // key -> authenticator of the last call
}

func newFakeRegistries() *fakeRegistries {
	return &fakeRegistries{
		mu:          sync.Mutex{},
		digests:     map[string]string{},
		tags:        map[string][]string{},
		failing:     map[string]error{},
		digestCalls: nil,
		auths:       map[string]authn.Authenticator{},
	}
}

func (f *fakeRegistries) Digest(_ context.Context, ref imageref.Ref, auth authn.Authenticator) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.digestCalls = append(f.digestCalls, ref.Key())
	f.auths[ref.Key()] = auth

	if err := f.failing[ref.Key()]; err != nil {
		return "", err
	}

	digest, ok := f.digests[ref.Key()]
	if !ok {
		return "", fmt.Errorf("%w %s", errNoSuchImage, ref)
	}

	return digest, nil
}

func (f *fakeRegistries) Tags(_ context.Context, ref imageref.Ref, _ authn.Authenticator) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.tags[ref.Name()], nil
}

func (f *fakeRegistries) AuthFor(reg *registry.Registry) authn.Authenticator {
	if reg == nil || reg.Auth == nil {
		return authn.Anonymous
	}

	return &authn.Basic{Username: reg.Auth.Username, Password: reg.Auth.Password}
}

func (f *fakeRegistries) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]string(nil), f.digestCalls...)
}

type harness struct {
	ctrl       *Controller
	cluster    *fakeCluster
	registries *fakeRegistries
	store      *state.Store
	metrics    *metrics.Metrics
}

func newHarness(t *testing.T, mutate func(cfg *Config)) *harness {
	t.Helper()

	cfg := Config{
		CheckInterval:  time.Minute,
		DryRun:         false,
		WaitRollout:    false,
		RolloutTimeout: time.Minute,
		Rollback:       false,
		Discovery:      Discovery{Enabled: false, Namespaces: nil},
		Registries:     []registry.Registry{{Name: dockerHub, Auth: nil}},
		Images:         nil,
		Deployments:    nil,
	}

	if mutate != nil {
		mutate(&cfg)
	}

	logger := slog.New(slog.DiscardHandler)
	cluster := newFakeCluster()
	registries := newFakeRegistries()
	store := state.NewStore(nil)
	m := metrics.New()

	notifier, err := notify.New(notify.Config{Channels: nil}, logger)
	require.NoError(t, err)

	return &harness{
		ctrl:       NewController(cfg, registries, cluster, store, notifier, m, logger),
		cluster:    cluster,
		registries: registries,
		store:      store,
		metrics:    m,
	}
}

func alwaysPull(name, image string) corev1.Container {
	return corev1.Container{Name: name, Image: image, ImagePullPolicy: corev1.PullAlways} //nolint:exhaustruct_v5
}

func staticNginx(cfg *Config) {
	cfg.Images = []registry.Image{{Name: nginxName, Registry: dockerHub, Tag: latestTag}}
	cfg.Deployments = []Deployment{
		{Kind: "", Name: "nginx-deployment", Namespace: testNamespace, Container: nginxName, Image: nginxName},
	}
}

const nginxKey = "index.docker.io/library/nginx:latest"

func TestStaticRestartsOnceWhenDigestDiffers(t *testing.T) {
	t.Parallel()

	h := newHarness(t, staticNginx)
	ref := h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Equal(t, []k8s.Ref{ref}, h.cluster.restarts)
	assert.InDelta(t, 1, h.metrics.Restarts.Value("Deployment", testNamespace, "nginx-deployment"), 0)

	// The pods still report the old image (the rollout has not got far):
	// restarting again for the same digest would be a loop.
	h.ctrl.checkAndUpdate(t.Context(), "")
	assert.Len(t, h.cluster.restarts, 1)

	// A newer push is a new digest, and gets its own restart.
	h.registries.digests[nginxKey] = "sha256:n3wer"
	h.ctrl.checkAndUpdate(t.Context(), "")
	assert.Len(t, h.cluster.restarts, 2)
}

func TestNoRestartWhenAlreadyRunningTheDigest(t *testing.T) {
	t.Parallel()

	h := newHarness(t, staticNginx)
	h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")},
		"docker.io/library/nginx@"+newDigest, "docker.io/library/nginx@"+newDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Empty(t, h.cluster.restarts)
}

func TestOneStalePodIsEnoughToRestart(t *testing.T) {
	t.Parallel()

	h := newHarness(t, staticNginx)
	h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")},
		"docker.io/library/nginx@"+newDigest, "docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Len(t, h.cluster.restarts, 1)
}

func TestImagesAreMatchedExactlyNotByPrefix(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		staticNginx(cfg)
		cfg.Deployments = append(cfg.Deployments,
			Deployment{Kind: "", Name: "exporter", Namespace: testNamespace, Container: "exporter", Image: "nginx-exporter"},
			Deployment{Kind: "", Name: "other", Namespace: testNamespace, Container: "o", Image: "library/nginx"},
		)
	})
	h.cluster.add(k8s.KindDeployment, testNamespace, "exporter", nil, nil,
		[]corev1.Container{alwaysPull("exporter", "nginx-exporter:latest")}, "docker.io/library/nginx-exporter@"+oldDigest)
	h.cluster.add(k8s.KindDeployment, testNamespace, "other", nil, nil,
		[]corev1.Container{alwaysPull("o", "library/nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	names := map[string]bool{}
	for _, ref := range h.cluster.restarts {
		names[ref.Name] = true
	}

	assert.True(t, names["nginx-deployment"])
	assert.True(t, names["other"], "library/nginx is the same repository as nginx")
	assert.False(t, names["exporter"], "nginx-exporter is a different repository")
}

func TestStatefulSetAndDaemonSetKinds(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		cfg.Images = []registry.Image{{Name: nginxName, Registry: dockerHub, Tag: latestTag}}
		cfg.Deployments = []Deployment{
			{Kind: "StatefulSet", Name: "db", Namespace: "data", Container: nginxName, Image: nginxName},
			{Kind: "DaemonSet", Name: "agent", Namespace: "kube-system", Container: nginxName, Image: nginxName},
		}
	})
	sts := h.cluster.add(k8s.KindStatefulSet, "data", "db", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	ds := h.cluster.add(k8s.KindDaemonSet, "kube-system", "agent", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.ElementsMatch(t, []k8s.Ref{sts, ds}, h.cluster.restarts)
}

func TestSkipsWhenImagePullPolicyIsNotAlways(t *testing.T) {
	t.Parallel()

	h := newHarness(t, staticNginx)
	h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{
			{Name: nginxName, Image: "nginx:latest", ImagePullPolicy: corev1.PullIfNotPresent}, //nolint:exhaustruct_v5
		},
		"docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Empty(t, h.cluster.restarts, "a restart would only start the cached image again")
}

func TestSkipsWhileARolloutIsInProgress(t *testing.T) {
	t.Parallel()

	h := newHarness(t, staticNginx)
	ref := h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.cluster.inFlight[ref] = true
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")
	assert.Empty(t, h.cluster.restarts)

	h.cluster.inFlight[ref] = false
	h.ctrl.checkAndUpdate(t.Context(), "")
	assert.Len(t, h.cluster.restarts, 1)
}

func TestAFailedRolloutDoesNotBlockTheNextDigest(t *testing.T) {
	t.Parallel()

	h := newHarness(t, staticNginx)
	ref := h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")
	assert.Equal(t, 1, h.cluster.restartCount())

	// The new image crashes, and the rollout passes its progress deadline.
	h.cluster.failed[ref] = true

	h.ctrl.checkAndUpdate(t.Context(), "")
	assert.Equal(t, 1, h.cluster.restartCount(), "the same digest is not restarted again")

	// A fix is pushed under the same tag: it must reach the workload.
	h.registries.digests[nginxKey] = "sha256:f1x"
	h.ctrl.checkAndUpdate(t.Context(), "")
	assert.Equal(t, 2, h.cluster.restartCount())
}

func TestDryRunChangesNothing(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		staticNginx(cfg)
		cfg.DryRun = true
	})
	h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Empty(t, h.cluster.restarts)

	_, acted := h.store.Acted("Deployment/default/nginx-deployment/nginx")
	assert.False(t, acted, "a dry run must not count as having acted")
}

func TestRegistryFailureIsReportedAndTheOthersStillRun(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		staticNginx(cfg)
		cfg.Images = append(cfg.Images, registry.Image{Name: redisName, Registry: dockerHub, Tag: latestTag})
		cfg.Deployments = append(cfg.Deployments,
			Deployment{Kind: "", Name: "cache", Namespace: testNamespace, Container: redisName, Image: redisName})
	})
	h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.cluster.add(k8s.KindDeployment, testNamespace, "cache", nil, nil,
		[]corev1.Container{alwaysPull(redisName, "redis:latest")}, "docker.io/library/redis@"+oldDigest)
	h.registries.digests["index.docker.io/library/redis:latest"] = newDigest
	h.registries.failing[nginxKey] = errRegistryDown

	h.ctrl.checkAndUpdate(t.Context(), "")

	require.Len(t, h.cluster.restarts, 1)
	assert.Equal(t, "cache", h.cluster.restarts[0].Name)
	assert.InDelta(t, 1, h.metrics.RegistryErrors.Value("index.docker.io"), 0)
	assert.InDelta(t, 1, h.metrics.Checks.Value("error"), 0)
}

func TestFilterLimitsTheCheck(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		staticNginx(cfg)
		cfg.Images = append(cfg.Images, registry.Image{Name: "myorg/myapp", Registry: dockerHub, Tag: "stable"})
		cfg.Deployments = append(cfg.Deployments,
			Deployment{Kind: "", Name: "app", Namespace: testNamespace, Container: appContainer, Image: "myorg/myapp"})
	})
	h.registries.digests[nginxKey] = newDigest
	h.registries.digests["index.docker.io/myorg/myapp:stable"] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "myorg/myapp")

	assert.Equal(t, []string{"index.docker.io/myorg/myapp:stable"}, h.registries.calls())
}

func discovered(annotations map[string]string) (map[string]string, map[string]string) {
	return map[string]string{policy.LabelWatch: "true"}, annotations
}

func withDiscovery(cfg *Config) {
	cfg.Discovery = Discovery{Enabled: true, Namespaces: nil}
}

func TestDiscoveryFindsWorkloadsAndSharesOneRegistryRequest(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withDiscovery)

	labels, annotations := discovered(nil)
	one := h.cluster.add(k8s.KindDeployment, "team-a", "web", labels, annotations,
		[]corev1.Container{alwaysPull(appContainer, "ghcr.io/me/app:stable")}, "ghcr.io/me/app@"+oldDigest)
	two := h.cluster.add(k8s.KindStatefulSet, "team-b", "worker", labels, annotations,
		[]corev1.Container{alwaysPull(appContainer, "ghcr.io/me/app:stable")}, "ghcr.io/me/app@"+oldDigest)
	h.cluster.add(k8s.KindDeployment, "team-c", "unlabelled", nil, nil,
		[]corev1.Container{alwaysPull(appContainer, "ghcr.io/me/app:stable")}, "ghcr.io/me/app@"+oldDigest)
	h.registries.digests["ghcr.io/me/app:stable"] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.ElementsMatch(t, []k8s.Ref{one, two}, h.cluster.restarts, "only labelled workloads are watched")
	assert.Equal(t, []string{"ghcr.io/me/app:stable"}, h.registries.calls(), "one request for both workloads")
	assert.InDelta(t, 2, h.metrics.Watched.Value(), 0)
}

func TestDiscoveryHonoursTheContainersAnnotationAndPinnedDigests(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withDiscovery)

	labels, annotations := discovered(map[string]string{policy.AnnotationContainers: appContainer})
	h.cluster.add(k8s.KindDeployment, testNamespace, "web", labels, annotations, []corev1.Container{
		alwaysPull(appContainer, "ghcr.io/me/app:stable"),
		alwaysPull("proxy", "ghcr.io/me/proxy:stable"),
	}, "ghcr.io/me/app@"+oldDigest)
	h.cluster.add(k8s.KindDeployment, testNamespace, "pinned", labels, nil, []corev1.Container{
		alwaysPull(appContainer, "ghcr.io/me/pinned@sha256:abc"),
	}, "ghcr.io/me/pinned@sha256:abc")
	h.registries.digests["ghcr.io/me/app:stable"] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Equal(t, []string{"ghcr.io/me/app:stable"}, h.registries.calls())
	assert.Len(t, h.cluster.restarts, 1)
}

func TestDiscoveryIgnoresWorkloadsWithBrokenAnnotations(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withDiscovery)

	labels, annotations := discovered(map[string]string{policy.AnnotationSemver: "not a constraint"})
	h.cluster.add(k8s.KindDeployment, testNamespace, "web", labels, annotations,
		[]corev1.Container{alwaysPull(appContainer, "ghcr.io/me/app:stable")}, "ghcr.io/me/app@"+oldDigest)

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Empty(t, h.registries.calls())
	assert.Empty(t, h.cluster.restarts)
}

func TestConfiguredWorkloadIsNotWatchedTwice(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		staticNginx(cfg)
		withDiscovery(cfg)
	})

	labels, annotations := discovered(nil)
	h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", labels, annotations,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Len(t, h.cluster.restarts, 1)
	assert.InDelta(t, 1, h.metrics.Watched.Value(), 0)
}

func TestDiscoveryUsesTheWorkloadsPullSecret(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withDiscovery)

	labels, annotations := discovered(nil)
	ref := h.cluster.add(k8s.KindDeployment, testNamespace, "web", labels, annotations,
		[]corev1.Container{alwaysPull(appContainer, "registry.example.com/team/app:stable")},
		"registry.example.com/team/app@"+oldDigest)

	workload := h.cluster.workloads[ref]
	workload.PullSecrets = []string{"regcred"}
	h.cluster.workloads[ref] = workload
	h.cluster.pullAuth["registry.example.com"] = dockerconfig.Credentials{Username: "bob", Password: "hunter2"}
	h.registries.digests["registry.example.com/team/app:stable"] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	basic, ok := h.registries.auths["registry.example.com/team/app:stable"].(*authn.Basic)
	require.True(t, ok, "expected basic auth from the pull secret")
	assert.Equal(t, "bob", basic.Username)
	assert.Len(t, h.cluster.restarts, 1)
}

func semverWorkload(h *harness, image string, extra map[string]string) {
	annotations := map[string]string{policy.AnnotationSemver: "^1"}
	maps.Copy(annotations, extra)

	labels, annotations := discovered(annotations)

	h.cluster.add(k8s.KindDeployment, testNamespace, "api", labels, annotations,
		[]corev1.Container{alwaysPull(appContainer, image)}, "ghcr.io/me/app@"+oldDigest)
}

func TestSemverMovesToTheNewestMatchingTag(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withDiscovery)
	semverWorkload(h, "ghcr.io/me/app:1.2.0", nil)
	h.registries.tags["ghcr.io/me/app"] = []string{latestTag, v120, "1.10.0", "1.9.9", "2.0.0", "1.11.0-rc.1"}
	h.registries.digests["ghcr.io/me/app:1.2.0"] = oldDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Equal(t, []string{"Deployment/default/api/app=ghcr.io/me/app:1.10.0"}, h.cluster.setImages)
	assert.Empty(t, h.cluster.restarts, "the tag change is the rollout; no extra restart")
	assert.Empty(t, h.registries.calls(), "no digest check for a workload that was just moved")
	assert.InDelta(t, 1, h.metrics.TagUpdates.Value("Deployment", testNamespace, "api"), 0)
}

func TestSemverNeverDowngrades(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withDiscovery)
	// The workload runs 1.5.0, which is outside "~1.2": the newest tag that
	// does satisfy the constraint (1.2.5) is older, and must not be applied.
	semverWorkload(h, "ghcr.io/me/app:1.5.0", map[string]string{policy.AnnotationSemver: "~1.2"})
	h.registries.tags["ghcr.io/me/app"] = []string{v120, "1.2.5", "1.5.0"}
	h.registries.digests["ghcr.io/me/app:1.5.0"] = oldDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Empty(t, h.cluster.setImages)
}

func TestSemverDryRunReportsWithoutChanging(t *testing.T) {
	t.Parallel()

	h := newHarness(t, withDiscovery)
	semverWorkload(h, "ghcr.io/me/app:1.2.0", map[string]string{policy.AnnotationDryRun: "true"})
	h.registries.tags["ghcr.io/me/app"] = []string{v120, v130}
	h.registries.digests["ghcr.io/me/app:1.2.0"] = oldDigest

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.Empty(t, h.cluster.setImages)
}

func TestFailedTagRolloutIsRolledBackAndNotRetried(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		withDiscovery(cfg)
		cfg.WaitRollout = true
		cfg.Rollback = true
	})
	semverWorkload(h, "ghcr.io/me/app:1.2.0", nil)
	h.registries.tags["ghcr.io/me/app"] = []string{v120, v130}
	h.registries.digests["ghcr.io/me/app:1.2.0"] = oldDigest
	h.cluster.waitErr = fmt.Errorf("%w: image does not start", k8s.ErrRolloutFailed)

	h.ctrl.checkAndUpdate(t.Context(), "")
	h.ctrl.watchers.Wait()

	assert.Equal(t, []string{
		"Deployment/default/api/app=ghcr.io/me/app:1.3.0",
		"Deployment/default/api/app=ghcr.io/me/app:1.2.0", // the rollback
	}, h.cluster.setImages)
	assert.InDelta(t, 1, h.metrics.Rollbacks.Value("Deployment", testNamespace, "api"), 0)
	assert.InDelta(t, 1, h.metrics.Rollouts.Value("failed"), 0)
	assert.Contains(t, h.store.RejectedTags("Deployment/default/api/app"), v130)

	// The next cycle sees 1.2.0 again, and must not pick the bad 1.3.0.
	h.ctrl.checkAndUpdate(t.Context(), "")
	h.ctrl.watchers.Wait()
	assert.Len(t, h.cluster.setImages, 2)
}

func TestFailedRolloutWithoutRollbackKeepsTheNewTag(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		withDiscovery(cfg)
		cfg.WaitRollout = true
	})
	semverWorkload(h, "ghcr.io/me/app:1.2.0", nil)
	h.registries.tags["ghcr.io/me/app"] = []string{v120, v130}
	h.cluster.waitErr = fmt.Errorf("%w: timed out", k8s.ErrRolloutFailed)

	h.ctrl.checkAndUpdate(t.Context(), "")
	h.ctrl.watchers.Wait()

	assert.Len(t, h.cluster.setImages, 1, "rollback is opt-in")
	assert.InDelta(t, 1, h.metrics.Rollouts.Value("failed"), 0)
}

func TestSuccessfulRolloutIsCounted(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(cfg *Config) {
		staticNginx(cfg)
		cfg.WaitRollout = true
	})
	h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
		[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
	h.registries.digests[nginxKey] = newDigest

	h.ctrl.checkAndUpdate(t.Context(), "")
	h.ctrl.watchers.Wait()

	assert.InDelta(t, 1, h.metrics.Rollouts.Value("succeeded"), 0)
}

func TestStateSurvivesAControllerRestart(t *testing.T) {
	t.Parallel()

	path := t.TempDir() + "/state.json"

	build := func() *harness {
		h := newHarness(t, staticNginx)
		h.store = state.NewStore(state.File{Path: path})
		h.ctrl.store = h.store
		h.cluster.add(k8s.KindDeployment, testNamespace, "nginx-deployment", nil, nil,
			[]corev1.Container{alwaysPull(nginxName, "nginx:latest")}, "docker.io/library/nginx@"+oldDigest)
		h.registries.digests[nginxKey] = newDigest

		return h
	}

	first := build()
	require.NoError(t, first.store.Load(t.Context()))
	first.ctrl.checkAndUpdate(t.Context(), "")
	assert.Len(t, first.cluster.restarts, 1)

	// A new process, with the same state file and the same stale pods: it
	// must not restart again for a digest it already acted on.
	second := build()
	require.NoError(t, second.store.Load(t.Context()))
	second.ctrl.checkAndUpdate(t.Context(), "")
	assert.Empty(t, second.cluster.restarts)
}

func TestTriggerQueuesWithoutBlockingAndReportsCoalescing(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)

	for range triggerQueue {
		assert.True(t, h.ctrl.Trigger("myorg/myapp"))
	}

	assert.False(t, h.ctrl.Trigger("myorg/myapp"), "a full queue means a check is already waiting")
}

func TestReadyAfterTheFirstCheck(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	assert.False(t, h.ctrl.Ready())

	h.ctrl.checkAndUpdate(t.Context(), "")

	assert.True(t, h.ctrl.Ready())
	assert.InDelta(t, 1, h.metrics.Checks.Value("ok"), 0)
}

func TestStartStopsOnCancelAndSavesState(t *testing.T) {
	t.Parallel()

	path := t.TempDir() + "/state.json"
	h := newHarness(t, staticNginx)
	h.store = state.NewStore(state.File{Path: path})
	h.ctrl.store = h.store
	h.registries.digests[nginxKey] = newDigest

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- h.ctrl.Start(ctx) }()

	require.Eventually(t, h.ctrl.Ready, 5*time.Second, 10*time.Millisecond)
	assert.True(t, h.ctrl.Trigger(""), "a webhook-style trigger is accepted while running")
	cancel()

	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("controller did not stop")
	}

	assert.FileExists(t, path, "state is flushed on the way out")
}

func TestDigestOf(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "sha256:abc", digestOf("docker.io/library/nginx@sha256:abc"))
	assert.Equal(t, "sha256:abc", digestOf("sha256:abc"))
	assert.True(t, allRun([]string{"x@sha256:a", "y@sha256:a"}, "sha256:a"))
	assert.False(t, allRun([]string{"x@sha256:a", "y@sha256:b"}, "sha256:a"))
	assert.False(t, allRun(nil, "sha256:a"))
}
