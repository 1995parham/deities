package k8s

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/1995parham/deities/internal/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

func newTestClient(objects ...runtime.Object) *Client {
	return NewClientWith(fake.NewClientset(objects...), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func selector() *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}} //nolint:exhaustruct_v5
}

func deployment(namespace, name string, labels map[string]string) *appsv1.Deployment {
	replicas := int32(2)

	return &appsv1.Deployment{ //nolint:exhaustruct_v5
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels}, //nolint:exhaustruct_v5
		Spec: appsv1.DeploymentSpec{ //nolint:exhaustruct_v5
			Replicas: &replicas,
			Selector: selector(),
			Template: corev1.PodTemplateSpec{ //nolint:exhaustruct_v5
				Spec: corev1.PodSpec{ //nolint:exhaustruct_v5
					Containers: []corev1.Container{ //nolint:exhaustruct_v5
						{Name: "app", Image: "ghcr.io/me/app:1.0.0", ImagePullPolicy: corev1.PullAlways},
						{Name: "proxy", Image: "envoy:1"},
					},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "regcred"}},
				},
			},
		},
	}
}

func TestParseKind(t *testing.T) {
	t.Parallel()

	kind, err := ParseKind("")
	require.NoError(t, err)
	assert.Equal(t, KindDeployment, kind, "an unset kind means Deployment, as it always did")

	for _, name := range []string{"Deployment", "StatefulSet", "DaemonSet"} {
		kind, err = ParseKind(name)
		require.NoError(t, err)
		assert.Equal(t, Kind(name), kind)
	}

	_, err = ParseKind("CronJob")
	require.ErrorIs(t, err, ErrUnsupportedKind)
}

func TestListWatchedFindsEveryKindByLabel(t *testing.T) {
	t.Parallel()

	watched := map[string]string{"deities.io/watch": "true"}

	client := newTestClient(
		deployment("prod", "web", watched),
		deployment("prod", "ignored", nil),
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "db", Labels: watched}},         //nolint:exhaustruct_v5
		&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-system", Name: "agent", Labels: watched}}, //nolint:exhaustruct_v5
	)

	all, err := client.ListWatched(t.Context(), nil, "deities.io/watch")
	require.NoError(t, err)

	refs := make([]Ref, 0, len(all))
	for _, workload := range all {
		refs = append(refs, workload.Ref)
	}

	assert.ElementsMatch(t, []Ref{
		{Kind: KindDeployment, Namespace: "prod", Name: "web"},
		{Kind: KindStatefulSet, Namespace: "prod", Name: "db"},
		{Kind: KindDaemonSet, Namespace: "kube-system", Name: "agent"},
	}, refs)

	onlyProd, err := client.ListWatched(t.Context(), []string{"prod"}, "deities.io/watch")
	require.NoError(t, err)
	assert.Len(t, onlyProd, 2)
}

func TestGetExposesContainersAndPullSecrets(t *testing.T) {
	t.Parallel()

	client := newTestClient(deployment("prod", "web", nil))
	ref := Ref{Kind: KindDeployment, Namespace: "prod", Name: "web"}

	workload, err := client.Get(t.Context(), ref)
	require.NoError(t, err)

	container, err := workload.Container("app")
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io/me/app:1.0.0", container.Image)
	assert.Equal(t, []string{"regcred"}, workload.PullSecrets)

	_, err = workload.Container("nope")
	require.ErrorIs(t, err, ErrContainerNotFound)

	_, err = client.Get(t.Context(), Ref{Kind: KindDeployment, Namespace: "prod", Name: "missing"})
	require.Error(t, err)
}

func TestRolloutRestartStampsThePodTemplate(t *testing.T) {
	t.Parallel()

	client := newTestClient(deployment("prod", "web", nil))
	ref := Ref{Kind: KindDeployment, Namespace: "prod", Name: "web"}

	require.NoError(t, client.RolloutRestart(t.Context(), ref))

	updated, err := client.clientset.AppsV1().Deployments("prod").Get(t.Context(), "web", metav1.GetOptions{}) //nolint:exhaustruct_v5
	require.NoError(t, err)

	stamp := updated.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]
	_, err = time.Parse(time.RFC3339, stamp)
	require.NoError(t, err, "restartedAt must be an RFC 3339 time, as kubectl writes it")
}

func TestRolloutRestartWorksForEveryKind(t *testing.T) {
	t.Parallel()

	client := newTestClient(
		&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "db"}},  //nolint:exhaustruct_v5
		&appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "agent"}}, //nolint:exhaustruct_v5
	)

	require.NoError(t, client.RolloutRestart(t.Context(), Ref{Kind: KindStatefulSet, Namespace: "prod", Name: "db"}))
	require.NoError(t, client.RolloutRestart(t.Context(), Ref{Kind: KindDaemonSet, Namespace: "prod", Name: "agent"}))
	require.ErrorIs(t,
		client.RolloutRestart(t.Context(), Ref{Kind: "CronJob", Namespace: "prod", Name: "x"}), ErrUnsupportedKind)

	sts, err := client.clientset.AppsV1().StatefulSets("prod").Get(t.Context(), "db", metav1.GetOptions{}) //nolint:exhaustruct_v5
	require.NoError(t, err)
	assert.NotEmpty(t, sts.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"])
}

func TestSetContainerImageChangesOnlyThatContainer(t *testing.T) {
	t.Parallel()

	client := newTestClient(deployment("prod", "web", nil))
	ref := Ref{Kind: KindDeployment, Namespace: "prod", Name: "web"}

	require.NoError(t, client.SetContainerImage(t.Context(), ref, "app", "ghcr.io/me/app:1.1.0"))

	workload, err := client.Get(t.Context(), ref)
	require.NoError(t, err)

	app, err := workload.Container("app")
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io/me/app:1.1.0", app.Image)

	proxy, err := workload.Container("proxy")
	require.NoError(t, err)
	assert.Equal(t, "envoy:1", proxy.Image)

	require.ErrorIs(t, client.SetContainerImage(t.Context(), ref, "nope", "x:1"), ErrContainerNotFound)
}

func pod(name string, ready bool, phase corev1.PodPhase, imageID string, deleting bool) *corev1.Pod {
	condition := corev1.ConditionFalse
	if ready {
		condition = corev1.ConditionTrue
	}

	pod := &corev1.Pod{ //nolint:exhaustruct_v5
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: name, Labels: map[string]string{"app": "web"}}, //nolint:exhaustruct_v5
		Status: corev1.PodStatus{ //nolint:exhaustruct_v5
			Phase:      phase,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: condition}}, //nolint:exhaustruct_v5
			ContainerStatuses: []corev1.ContainerStatus{ //nolint:exhaustruct_v5
				{Name: "app", Ready: ready, ImageID: imageID},
			},
		},
	}

	if deleting {
		now := metav1.Now()
		pod.DeletionTimestamp = &now
	}

	return pod
}

func TestReadyImageIDsOnlyCountsReadyRunningPods(t *testing.T) {
	t.Parallel()

	client := newTestClient(
		deployment("prod", "web", nil),
		pod("ready-1", true, corev1.PodRunning, "ghcr.io/me/app@sha256:aaa", false),
		pod("ready-2", true, corev1.PodRunning, "ghcr.io/me/app@sha256:bbb", false),
		pod("not-ready", false, corev1.PodRunning, "ghcr.io/me/app@sha256:ccc", false),
		pod("pending", true, corev1.PodPending, "ghcr.io/me/app@sha256:ddd", false),
		pod("terminating", true, corev1.PodRunning, "ghcr.io/me/app@sha256:eee", true),
	)

	workload, err := client.Get(t.Context(), Ref{Kind: KindDeployment, Namespace: "prod", Name: "web"})
	require.NoError(t, err)

	ids, err := client.ReadyImageIDs(t.Context(), workload, "app")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ghcr.io/me/app@sha256:aaa", "ghcr.io/me/app@sha256:bbb"}, ids)

	_, err = client.ReadyImageIDs(t.Context(), workload, "proxy")
	var notFound ContainerNotFoundError
	require.ErrorAs(t, err, &notFound)
}

func int32p(value int32) *int32 { return &value }

func TestDeploymentStatus(t *testing.T) {
	t.Parallel()

	build := func(mutate func(d *appsv1.Deployment)) *appsv1.Deployment {
		d := deployment("prod", "web", nil)
		d.Generation = 3
		d.Status = appsv1.DeploymentStatus{ //nolint:exhaustruct_v5
			ObservedGeneration: 3, Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2,
		}
		mutate(d)

		return d
	}

	done, _, err := deploymentStatus(build(func(*appsv1.Deployment) {}))
	require.NoError(t, err)
	assert.True(t, done)

	for name, mutate := range map[string]func(d *appsv1.Deployment){
		"spec not yet observed": func(d *appsv1.Deployment) { d.Status.ObservedGeneration = 2 },
		"too few updated":       func(d *appsv1.Deployment) { d.Status.UpdatedReplicas = 1 },
		"old replicas linger":   func(d *appsv1.Deployment) { d.Status.Replicas = 3 },
		"updated not available": func(d *appsv1.Deployment) { d.Status.AvailableReplicas = 1 },
	} {
		done, message, err := deploymentStatus(build(mutate))
		require.NoError(t, err, name)
		assert.False(t, done, name)
		assert.NotEmpty(t, message, name)
	}

	failed := build(func(d *appsv1.Deployment) {
		d.Status.Conditions = []appsv1.DeploymentCondition{ //nolint:exhaustruct_v5
			{Type: appsv1.DeploymentProgressing, Reason: "ProgressDeadlineExceeded", Message: "deadline"},
		}
	})
	_, _, err = deploymentStatus(failed)
	require.ErrorIs(t, err, ErrRolloutFailed)
}

func TestStatefulSetAndDaemonSetStatus(t *testing.T) {
	t.Parallel()

	sts := &appsv1.StatefulSet{ //nolint:exhaustruct_v5
		ObjectMeta: metav1.ObjectMeta{Generation: 1},            //nolint:exhaustruct_v5
		Spec:       appsv1.StatefulSetSpec{Replicas: int32p(2)}, //nolint:exhaustruct_v5
		Status: appsv1.StatefulSetStatus{ //nolint:exhaustruct_v5
			ObservedGeneration: 1, UpdatedReplicas: 2, ReadyReplicas: 2,
			CurrentRevision: "r1", UpdateRevision: "r1",
		},
	}

	done, _ := statefulSetStatus(sts)
	assert.True(t, done)

	sts.Status.UpdateRevision = "r2"
	done, _ = statefulSetStatus(sts)
	assert.False(t, done)

	sts.Spec.UpdateStrategy.Type = appsv1.OnDeleteStatefulSetStrategyType
	done, _ = statefulSetStatus(sts)
	assert.True(t, done, "OnDelete rollouts are driven by people, so there is nothing to wait for")

	ds := &appsv1.DaemonSet{ //nolint:exhaustruct_v5
		ObjectMeta: metav1.ObjectMeta{Generation: 1}, //nolint:exhaustruct_v5
		Status: appsv1.DaemonSetStatus{ //nolint:exhaustruct_v5
			ObservedGeneration: 1, DesiredNumberScheduled: 3, UpdatedNumberScheduled: 3, NumberAvailable: 3,
		},
	}

	done, _ = daemonSetStatus(ds)
	assert.True(t, done)

	ds.Status.NumberAvailable = 2
	done, _ = daemonSetStatus(ds)
	assert.False(t, done)
}

func TestWaitRolloutReturnsWhenDone(t *testing.T) {
	t.Parallel()

	d := deployment("prod", "web", nil)
	d.Generation = 1
	d.Status = appsv1.DeploymentStatus{ //nolint:exhaustruct_v5
		ObservedGeneration: 1, Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2,
	}

	client := newTestClient(d)

	require.NoError(t, client.WaitRollout(t.Context(), Ref{Kind: KindDeployment, Namespace: "prod", Name: "web"}, time.Minute))
}

func TestWaitRolloutStopsWithTheContext(t *testing.T) {
	t.Parallel()

	d := deployment("prod", "web", nil) // status is all zero: never complete
	client := newTestClient(d)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	err := client.WaitRollout(ctx, Ref{Kind: KindDeployment, Namespace: "prod", Name: "web"}, time.Hour)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestPullSecretAuth(t *testing.T) {
	t.Parallel()

	config, err := json.Marshal(map[string]any{"auths": map[string]any{
		"ghcr.io": map[string]string{"username": "bob", "password": "hunter2"},
	}})
	require.NoError(t, err)

	client := newTestClient(&corev1.Secret{ //nolint:exhaustruct_v5
		ObjectMeta: metav1.ObjectMeta{Namespace: "prod", Name: "regcred"}, //nolint:exhaustruct_v5
		Type:       corev1.SecretTypeDockerConfigJson,
		Data:       map[string][]byte{corev1.DockerConfigJsonKey: config},
	})

	creds, found, err := client.PullSecretAuth(t.Context(), "prod", []string{"regcred"}, "ghcr.io")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "bob", creds.Username)

	_, found, err = client.PullSecretAuth(t.Context(), "prod", []string{"regcred"}, "gcr.io")
	require.NoError(t, err)
	assert.False(t, found)

	_, _, err = client.PullSecretAuth(t.Context(), "prod", []string{"missing"}, "ghcr.io")
	require.Error(t, err)
}

func TestConfigMapBackendRoundTrip(t *testing.T) {
	t.Parallel()

	client := newTestClient()
	backend := client.ConfigMapBackend("deities-system", "deities-state")

	empty, err := backend.Load(t.Context())
	require.NoError(t, err, "a missing ConfigMap is an empty state, not an error")
	assert.Empty(t, empty.Digests)

	store := state.NewStore(backend)
	store.SetDigest("img", "sha256:a")
	store.SetActed("Deployment/prod/web/app", "sha256:a")
	require.NoError(t, store.Flush(t.Context())) // creates the ConfigMap

	store.SetDigest("img", "sha256:b")
	require.NoError(t, store.Flush(t.Context())) // updates it

	reloaded := state.NewStore(backend)
	require.NoError(t, reloaded.Load(t.Context()))

	digest, ok := reloaded.Digest("img")
	assert.True(t, ok)
	assert.Equal(t, "sha256:b", digest)

	acted, ok := reloaded.Acted("Deployment/prod/web/app")
	assert.True(t, ok)
	assert.Equal(t, "sha256:a", acted)
}
