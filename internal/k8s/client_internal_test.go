package k8s

import (
	"context"
	"encoding/json"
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

// Names that the tests use many times.
const (
	prodNamespace = "prod"
	pullSecret    = "regcred"
	appContainer  = "app"
	agentName     = "agent"
	webName       = "web"
)

func newTestClient(objects ...runtime.Object) *Client {
	return NewClientWith(fake.NewClientset(objects...), slog.New(slog.DiscardHandler))
}

func selector() *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: map[string]string{"app": webName}} //nolint:exhaustruct_v5
}

// deployment returns a Deployment in the prod namespace.
func deployment(name string, labels map[string]string) *appsv1.Deployment {
	replicas := int32(2)

	return &appsv1.Deployment{ //nolint:exhaustruct_v5
		Namespace: prodNamespace, Name: name, Labels: labels, //nolint:exhaustruct_v5
		Spec: appsv1.DeploymentSpec{ //nolint:exhaustruct_v5
			Replicas: &replicas,
			Selector: selector(),
			Template: corev1.PodTemplateSpec{ //nolint:exhaustruct_v5
				Spec: corev1.PodSpec{ //nolint:exhaustruct_v5
					Containers: []corev1.Container{ //nolint:exhaustruct_v5
						{Name: appContainer, Image: "ghcr.io/me/app:1.0.0", ImagePullPolicy: corev1.PullAlways}, //nolint:exhaustruct_v5
						{Name: "proxy", Image: "envoy:1"}, //nolint:exhaustruct_v5
					},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: pullSecret}},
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
		deployment(webName, watched),
		deployment("ignored", nil),
		&appsv1.StatefulSet{Namespace: prodNamespace, Name: "db", Labels: watched},    //nolint:exhaustruct_v5
		&appsv1.DaemonSet{Namespace: "kube-system", Name: agentName, Labels: watched}, //nolint:exhaustruct_v5
	)

	all, err := client.ListWatched(t.Context(), nil, "deities.io/watch")
	require.NoError(t, err)

	refs := make([]Ref, 0, len(all))
	for _, workload := range all {
		refs = append(refs, workload.Ref)
	}

	assert.ElementsMatch(t, []Ref{
		{Kind: KindDeployment, Namespace: prodNamespace, Name: webName},
		{Kind: KindStatefulSet, Namespace: prodNamespace, Name: "db"},
		{Kind: KindDaemonSet, Namespace: "kube-system", Name: agentName},
	}, refs)

	onlyProd, err := client.ListWatched(t.Context(), []string{prodNamespace}, "deities.io/watch")
	require.NoError(t, err)
	assert.Len(t, onlyProd, 2)
}

func TestGetExposesContainersAndPullSecrets(t *testing.T) {
	t.Parallel()

	client := newTestClient(deployment(webName, nil))
	ref := Ref{Kind: KindDeployment, Namespace: prodNamespace, Name: webName}

	workload, err := client.Get(t.Context(), ref)
	require.NoError(t, err)

	container, err := workload.Container(appContainer)
	require.NoError(t, err)
	assert.Equal(t, "ghcr.io/me/app:1.0.0", container.Image)
	assert.Equal(t, []string{pullSecret}, workload.PullSecrets)

	_, err = workload.Container("nope")
	require.ErrorIs(t, err, ErrContainerNotFound)

	_, err = client.Get(t.Context(), Ref{Kind: KindDeployment, Namespace: prodNamespace, Name: "missing"})
	require.Error(t, err)
}

func TestRolloutRestartStampsThePodTemplate(t *testing.T) {
	t.Parallel()

	client := newTestClient(deployment(webName, nil))
	ref := Ref{Kind: KindDeployment, Namespace: prodNamespace, Name: webName}

	require.NoError(t, client.RolloutRestart(t.Context(), ref))

	//nolint:exhaustruct_v5 // the default options.
	updated, err := client.clientset.AppsV1().Deployments(prodNamespace).Get(t.Context(), webName, metav1.GetOptions{})
	require.NoError(t, err)

	stamp := updated.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]
	_, err = time.Parse(time.RFC3339, stamp)
	require.NoError(t, err, "restartedAt must be an RFC 3339 time, as kubectl writes it")
}

func TestRolloutRestartWorksForEveryKind(t *testing.T) {
	t.Parallel()

	client := newTestClient(
		&appsv1.StatefulSet{Namespace: prodNamespace, Name: "db"},    //nolint:exhaustruct_v5
		&appsv1.DaemonSet{Namespace: prodNamespace, Name: agentName}, //nolint:exhaustruct_v5
	)

	statefulSet := Ref{Kind: KindStatefulSet, Namespace: prodNamespace, Name: "db"}
	daemonSet := Ref{Kind: KindDaemonSet, Namespace: prodNamespace, Name: agentName}

	require.NoError(t, client.RolloutRestart(t.Context(), statefulSet))
	require.NoError(t, client.RolloutRestart(t.Context(), daemonSet))
	require.ErrorIs(t,
		client.RolloutRestart(t.Context(), Ref{Kind: "CronJob", Namespace: prodNamespace, Name: "x"}), ErrUnsupportedKind)

	//nolint:exhaustruct_v5 // the default options.
	sts, err := client.clientset.AppsV1().StatefulSets(prodNamespace).Get(t.Context(), "db", metav1.GetOptions{})
	require.NoError(t, err)
	assert.NotEmpty(t, sts.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"])
}

func TestSetContainerImageChangesOnlyThatContainer(t *testing.T) {
	t.Parallel()

	client := newTestClient(deployment(webName, nil))
	ref := Ref{Kind: KindDeployment, Namespace: prodNamespace, Name: webName}

	require.NoError(t, client.SetContainerImage(t.Context(), ref, "app", "ghcr.io/me/app:1.1.0"))

	workload, err := client.Get(t.Context(), ref)
	require.NoError(t, err)

	app, err := workload.Container(appContainer)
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
		Namespace: prodNamespace, Name: name, Labels: map[string]string{"app": webName}, //nolint:exhaustruct_v5
		Status: corev1.PodStatus{ //nolint:exhaustruct_v5
			Phase:      phase,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: condition}}, //nolint:exhaustruct_v5
			ContainerStatuses: []corev1.ContainerStatus{ //nolint:exhaustruct_v5
				{Name: appContainer, Ready: ready, ImageID: imageID}, //nolint:exhaustruct_v5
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
		deployment(webName, nil),
		pod("ready-1", true, corev1.PodRunning, "ghcr.io/me/app@sha256:aaa", false),
		pod("ready-2", true, corev1.PodRunning, "ghcr.io/me/app@sha256:bbb", false),
		pod("not-ready", false, corev1.PodRunning, "ghcr.io/me/app@sha256:ccc", false),
		pod("pending", true, corev1.PodPending, "ghcr.io/me/app@sha256:ddd", false),
		pod("terminating", true, corev1.PodRunning, "ghcr.io/me/app@sha256:eee", true),
	)

	workload, err := client.Get(t.Context(), Ref{Kind: KindDeployment, Namespace: prodNamespace, Name: webName})
	require.NoError(t, err)

	ids, err := client.ReadyImageIDs(t.Context(), workload, appContainer)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ghcr.io/me/app@sha256:aaa", "ghcr.io/me/app@sha256:bbb"}, ids)

	_, err = client.ReadyImageIDs(t.Context(), workload, "proxy")

	var notFound ContainerNotFoundError
	require.ErrorAs(t, err, &notFound)
}

func TestDeploymentStatus(t *testing.T) {
	t.Parallel()

	build := func(mutate func(d *appsv1.Deployment)) *appsv1.Deployment {
		d := deployment(webName, nil)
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
		//nolint:exhaustruct_v5 // only the fields deploymentStatus reads.
		d.Status.Conditions = []appsv1.DeploymentCondition{
			{Type: appsv1.DeploymentProgressing, Reason: "ProgressDeadlineExceeded", Message: "deadline"},
		}
	})
	_, _, err = deploymentStatus(failed)
	require.ErrorIs(t, err, ErrRolloutFailed)
}

func TestStatefulSetAndDaemonSetStatus(t *testing.T) {
	t.Parallel()

	sts := &appsv1.StatefulSet{ //nolint:exhaustruct_v5
		Generation: 1,                                               //nolint:exhaustruct_v5
		Spec:       appsv1.StatefulSetSpec{Replicas: new(int32(2))}, //nolint:exhaustruct_v5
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

	// A partition of 1 updates one of the two pods, and the revision stays r1.
	//nolint:exhaustruct_v5 // only the partition matters here.
	sts.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{Partition: new(int32(1))}
	sts.Status.UpdatedReplicas = 1
	done, _ = statefulSetStatus(sts)
	assert.True(t, done, "a partitioned rollout is done when the pods from the partition up are updated")

	sts.Status.UpdatedReplicas = 0
	done, _ = statefulSetStatus(sts)
	assert.False(t, done)

	sts.Spec.UpdateStrategy.Type = appsv1.OnDeleteStatefulSetStrategyType
	done, _ = statefulSetStatus(sts)
	assert.True(t, done, "OnDelete rollouts are driven by people, so there is nothing to wait for")

	ds := &appsv1.DaemonSet{ //nolint:exhaustruct_v5
		Generation: 1, //nolint:exhaustruct_v5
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

	d := deployment(webName, nil)
	d.Generation = 1
	d.Status = appsv1.DeploymentStatus{ //nolint:exhaustruct_v5
		ObservedGeneration: 1, Replicas: 2, UpdatedReplicas: 2, AvailableReplicas: 2,
	}

	client := newTestClient(d)

	ref := Ref{Kind: KindDeployment, Namespace: prodNamespace, Name: webName}

	require.NoError(t, client.WaitRollout(t.Context(), ref, time.Minute))
}

func TestWaitRolloutStopsWithTheContext(t *testing.T) {
	t.Parallel()

	d := deployment(webName, nil) // status is all zero: never complete
	client := newTestClient(d)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	err := client.WaitRollout(ctx, Ref{Kind: KindDeployment, Namespace: prodNamespace, Name: webName}, time.Hour)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestPullSecretAuth(t *testing.T) {
	t.Parallel()

	config, err := json.Marshal(map[string]any{"auths": map[string]any{
		"ghcr.io": map[string]string{"username": "bob", "password": "hunter2"},
	}})
	require.NoError(t, err)

	client := newTestClient(&corev1.Secret{ //nolint:exhaustruct_v5
		Namespace: prodNamespace, Name: pullSecret, //nolint:exhaustruct_v5
		Type: corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{corev1.DockerConfigJsonKey: config},
	})

	creds, found, err := client.PullSecretAuth(t.Context(), prodNamespace, []string{pullSecret}, "ghcr.io")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "bob", creds.Username)

	_, found, err = client.PullSecretAuth(t.Context(), prodNamespace, []string{pullSecret}, "gcr.io")
	require.NoError(t, err)
	assert.False(t, found)

	_, _, err = client.PullSecretAuth(t.Context(), prodNamespace, []string{"missing"}, "ghcr.io")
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
