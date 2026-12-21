package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/1995parham/deities/internal/dockerconfig"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// Config represents Kubernetes client configuration. An empty Kubeconfig
// means "use the in-cluster config".
type Config struct {
	Kubeconfig string `json:"kubeconfig" koanf:"kubeconfig"`
}

type Client struct {
	clientset kubernetes.Interface
	logger    *slog.Logger
}

func NewClient(kubeconfig string, logger *slog.Logger) (*Client, error) {
	kubeconfig = os.ExpandEnv(kubeconfig)

	config, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes config: %w", err)
	}

	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	return NewClientWith(clientset, logger), nil
}

// NewClientWith wraps an existing clientset, which is how tests use a fake one.
func NewClientWith(clientset kubernetes.Interface, logger *slog.Logger) *Client {
	return &Client{
		clientset: clientset,
		logger:    logger,
	}
}

func Provide(cfg Config, logger *slog.Logger) (*Client, error) {
	return NewClient(cfg.Kubeconfig, logger)
}

func fromDeployment(obj *appsv1.Deployment) Workload {
	return Workload{
		Kind: KindDeployment, Namespace: obj.Namespace, Name: obj.Name,
		Labels:      obj.Labels,
		Annotations: obj.Annotations,
		Selector:    obj.Spec.Selector,
		Containers:  obj.Spec.Template.Spec.Containers,
		PullSecrets: secretNames(obj.Spec.Template.Spec.ImagePullSecrets),
	}
}

func fromStatefulSet(obj *appsv1.StatefulSet) Workload {
	return Workload{
		Kind: KindStatefulSet, Namespace: obj.Namespace, Name: obj.Name,
		Labels:      obj.Labels,
		Annotations: obj.Annotations,
		Selector:    obj.Spec.Selector,
		Containers:  obj.Spec.Template.Spec.Containers,
		PullSecrets: secretNames(obj.Spec.Template.Spec.ImagePullSecrets),
	}
}

func fromDaemonSet(obj *appsv1.DaemonSet) Workload {
	return Workload{
		Kind: KindDaemonSet, Namespace: obj.Namespace, Name: obj.Name,
		Labels:      obj.Labels,
		Annotations: obj.Annotations,
		Selector:    obj.Spec.Selector,
		Containers:  obj.Spec.Template.Spec.Containers,
		PullSecrets: secretNames(obj.Spec.Template.Spec.ImagePullSecrets),
	}
}

func secretNames(refs []corev1.LocalObjectReference) []string {
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		names = append(names, ref.Name)
	}

	return names
}

// Get returns one workload.
func (c *Client) Get(ctx context.Context, ref Ref) (Workload, error) {
	switch ref.Kind {
	case KindDeployment:
		//nolint:exhaustruct_v5 // the default options.
		obj, err := c.clientset.AppsV1().Deployments(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return Workload{}, fmt.Errorf("failed to get %s: %w", ref, err)
		}

		return fromDeployment(obj), nil
	case KindStatefulSet:
		//nolint:exhaustruct_v5 // the default options.
		obj, err := c.clientset.AppsV1().StatefulSets(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return Workload{}, fmt.Errorf("failed to get %s: %w", ref, err)
		}

		return fromStatefulSet(obj), nil
	case KindDaemonSet:
		//nolint:exhaustruct_v5 // the default options.
		obj, err := c.clientset.AppsV1().DaemonSets(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return Workload{}, fmt.Errorf("failed to get %s: %w", ref, err)
		}

		return fromDaemonSet(obj), nil
	default:
		return Workload{}, fmt.Errorf("%w: %q", ErrUnsupportedKind, ref.Kind)
	}
}

// ListWatched returns every workload, of every supported kind, that carries the
// label "<labelKey>=true". namespaces limits the search; empty means the whole
// cluster. A kind or namespace the service account may not list is skipped
// with a warning rather than failing the whole discovery.
func (c *Client) ListWatched(ctx context.Context, namespaces []string, labelKey string) ([]Workload, error) {
	if len(namespaces) == 0 {
		namespaces = []string{metav1.NamespaceAll}
	}

	options := metav1.ListOptions{LabelSelector: labelKey + "=true"} //nolint:exhaustruct_v5

	var (
		out      []Workload
		failures []error
	)

	for _, namespace := range namespaces {
		workloads, namespaceFailures := c.listNamespace(ctx, namespace, options)
		out = append(out, workloads...)
		failures = append(failures, namespaceFailures...)
	}

	if len(failures) == kindCount*len(namespaces) {
		// Nothing could be listed at all: that is an error, not an empty cluster.
		return nil, errors.Join(failures...)
	}

	for _, failure := range failures {
		c.logger.Warn("Discovery incomplete", slog.String("error", failure.Error()))
	}

	return out, nil
}

// RolloutRestart does what `kubectl rollout restart` does: it stamps the pod
// template with the current time, which makes the controller roll new pods.
func (c *Client) RolloutRestart(ctx context.Context, ref Ref) error {
	return c.mutate(ctx, ref, func(template *corev1.PodTemplateSpec) error {
		if template.Annotations == nil {
			template.Annotations = make(map[string]string)
		}

		template.Annotations["kubectl.kubernetes.io/restartedAt"] = time.Now().Format(time.RFC3339)

		return nil
	})
}

// SetContainerImage changes the image of one container, which makes the
// workload roll out by itself.
func (c *Client) SetContainerImage(ctx context.Context, ref Ref, container, image string) error {
	return c.mutate(ctx, ref, func(template *corev1.PodTemplateSpec) error {
		for i := range template.Spec.Containers {
			if template.Spec.Containers[i].Name == container {
				template.Spec.Containers[i].Image = image

				return nil
			}
		}

		return fmt.Errorf("%w: %s in %s", ErrContainerNotFound, container, ref)
	})
}

// ReadyImageIDs returns the image ID that every ready, running pod of the
// workload reports for the container. A workload with no such pod yields a
// ContainerNotFoundError.
func (c *Client) ReadyImageIDs(ctx context.Context, w Workload, container string) ([]string, error) {
	pods, err := c.clientset.CoreV1().Pods(w.Namespace).List(
		ctx,
		metav1.ListOptions{ //nolint:exhaustruct_v5
			LabelSelector: metav1.FormatLabelSelector(w.Selector),
		},
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list pods for %s: %w", w.Ref, err)
	}

	var imageIDs []string

	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning || !isPodReady(pod) {
			continue
		}

		for _, containerStatus := range pod.Status.ContainerStatuses {
			if containerStatus.Name == container && containerStatus.Ready {
				imageIDs = append(imageIDs, containerStatus.ImageID)
			}
		}
	}

	if len(imageIDs) == 0 {
		return nil, ContainerNotFoundError{Container: container, Namespace: w.Namespace, Name: w.Name}
	}

	return imageIDs, nil
}

func isPodReady(pod *corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady && condition.Status == corev1.ConditionTrue {
			return true
		}
	}

	return false
}

// RolloutStatus reports whether the workload has finished rolling out its
// latest pod template, with a description of what it is waiting for. It returns
// ErrRolloutFailed when the workload itself says it has given up.
func (c *Client) RolloutStatus(ctx context.Context, ref Ref) (bool, string, error) {
	switch ref.Kind {
	case KindDeployment:
		//nolint:exhaustruct_v5 // the default options.
		obj, err := c.clientset.AppsV1().Deployments(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return false, "", fmt.Errorf("failed to get %s: %w", ref, err)
		}

		return deploymentStatus(obj)
	case KindStatefulSet:
		//nolint:exhaustruct_v5 // the default options.
		obj, err := c.clientset.AppsV1().StatefulSets(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return false, "", fmt.Errorf("failed to get %s: %w", ref, err)
		}

		done, message := statefulSetStatus(obj)

		return done, message, nil
	case KindDaemonSet:
		//nolint:exhaustruct_v5 // the default options.
		obj, err := c.clientset.AppsV1().DaemonSets(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return false, "", fmt.Errorf("failed to get %s: %w", ref, err)
		}

		done, message := daemonSetStatus(obj)

		return done, message, nil
	default:
		return false, "", fmt.Errorf("%w: %q", ErrUnsupportedKind, ref.Kind)
	}
}

// Rollout messages that every workload kind reports.
const (
	specNotObserved = "waiting for the new spec to be observed"
	rolloutComplete = "complete"
)

func deploymentStatus(obj *appsv1.Deployment) (bool, string, error) {
	for _, condition := range obj.Status.Conditions {
		if condition.Type == appsv1.DeploymentProgressing && condition.Reason == "ProgressDeadlineExceeded" {
			return false, "", fmt.Errorf("%w: %s", ErrRolloutFailed, condition.Message)
		}
	}

	replicas := desiredReplicas(obj.Spec.Replicas)

	switch {
	case obj.Generation > obj.Status.ObservedGeneration:
		return false, specNotObserved, nil
	case obj.Status.UpdatedReplicas < replicas:
		return false, fmt.Sprintf("%d of %d replicas updated", obj.Status.UpdatedReplicas, replicas), nil
	case obj.Status.Replicas > obj.Status.UpdatedReplicas:
		return false, fmt.Sprintf(
			"%d old replicas pending termination", obj.Status.Replicas-obj.Status.UpdatedReplicas,
		), nil
	case obj.Status.AvailableReplicas < obj.Status.UpdatedReplicas:
		return false, fmt.Sprintf(
			"%d of %d updated replicas available", obj.Status.AvailableReplicas, obj.Status.UpdatedReplicas,
		), nil
	default:
		return true, rolloutComplete, nil
	}
}

func statefulSetStatus(obj *appsv1.StatefulSet) (bool, string) {
	if obj.Spec.UpdateStrategy.Type == appsv1.OnDeleteStatefulSetStrategyType {
		return true, "updateStrategy is OnDelete; pods are replaced manually"
	}

	replicas := desiredReplicas(obj.Spec.Replicas)
	partition := statefulSetPartition(obj)

	switch {
	case obj.Generation > obj.Status.ObservedGeneration:
		return false, specNotObserved
	case obj.Status.UpdatedReplicas < replicas-partition:
		return false, fmt.Sprintf("%d of %d replicas updated", obj.Status.UpdatedReplicas, replicas-partition)
	case obj.Status.ReadyReplicas < replicas:
		return false, fmt.Sprintf("%d of %d replicas ready", obj.Status.ReadyReplicas, replicas)
	case partition > 0:
		return true, "partitioned rollout complete"
	case obj.Status.UpdateRevision != obj.Status.CurrentRevision:
		return false, "waiting for the update revision to become current"
	default:
		return true, rolloutComplete
	}
}

// desiredReplicas reads the replicas of a workload spec, which default to one.
func desiredReplicas(replicas *int32) int32 {
	if replicas == nil {
		return 1
	}

	return *replicas
}

// statefulSetPartition returns the partition of a rolling update, or zero.
// With a partition only the pods from the partition up are updated, and the
// update revision never becomes current, as `kubectl rollout status` reads it.
func statefulSetPartition(obj *appsv1.StatefulSet) int32 {
	if rolling := obj.Spec.UpdateStrategy.RollingUpdate; rolling != nil && rolling.Partition != nil {
		return *rolling.Partition
	}

	return 0
}

func daemonSetStatus(obj *appsv1.DaemonSet) (bool, string) {
	if obj.Spec.UpdateStrategy.Type == appsv1.OnDeleteDaemonSetStrategyType {
		return true, "updateStrategy is OnDelete; pods are replaced manually"
	}

	desired := obj.Status.DesiredNumberScheduled

	switch {
	case obj.Generation > obj.Status.ObservedGeneration:
		return false, specNotObserved
	case obj.Status.UpdatedNumberScheduled < desired:
		return false, fmt.Sprintf("%d of %d nodes updated", obj.Status.UpdatedNumberScheduled, desired)
	case obj.Status.NumberAvailable < desired:
		return false, fmt.Sprintf("%d of %d updated pods available", obj.Status.NumberAvailable, desired)
	default:
		return true, rolloutComplete
	}
}

const rolloutPollInterval = 5 * time.Second

// WaitRollout polls until the workload has finished rolling out, it reports
// failure, or timeout passes. A timeout is reported as ErrRolloutFailed with
// the last thing the workload was waiting for.
func (c *Client) WaitRollout(ctx context.Context, ref Ref, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	ticker := time.NewTicker(rolloutPollInterval)
	defer ticker.Stop()

	last := "no status observed"

	for {
		done, message, err := c.RolloutStatus(ctx, ref)

		switch {
		case err != nil && errors.Is(err, ErrRolloutFailed):
			return err
		case err != nil:
			// A transient API error should not fail the rollout; keep waiting.
			c.logger.Debug("Rollout status unavailable",
				slog.String("workload", ref.String()),
				slog.String("error", err.Error()),
			)
		case done:
			return nil
		default:
			last = message
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", ref, ctx.Err())
		case <-deadline.C:
			return fmt.Errorf("%w: %s did not finish within %s (%s)", ErrRolloutFailed, ref, timeout, last)
		case <-ticker.C:
		}
	}
}

// PullSecretAuth looks the registry host up in the named imagePullSecrets
// (type kubernetes.io/dockerconfigjson) of a namespace, and returns the
// credentials stored there, which is what the kubelet itself would use.
func (c *Client) PullSecretAuth(
	ctx context.Context,
	namespace string,
	secretNames []string,
	registryHost string,
) (dockerconfig.Credentials, bool, error) {
	for _, name := range secretNames {
		secret, err := c.clientset.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{}) //nolint:exhaustruct_v5
		if err != nil {
			return dockerconfig.Credentials{Username: "", Password: ""}, false,
				fmt.Errorf("failed to get pull secret %s/%s: %w", namespace, name, err)
		}

		creds, found, err := dockerconfig.Find(secret.Data[corev1.DockerConfigJsonKey], registryHost)
		if err != nil {
			return dockerconfig.Credentials{Username: "", Password: ""}, false,
				fmt.Errorf("pull secret %s/%s: %w", namespace, name, err)
		}

		if found {
			return creds, true, nil
		}
	}

	return dockerconfig.Credentials{Username: "", Password: ""}, false, nil
}

// kindCount is the number of workload kinds that listNamespace lists.
const kindCount = 3

// listNamespace lists the workloads of every supported kind in one namespace.
// It returns one failure for each kind that could not be listed.
func (c *Client) listNamespace(
	ctx context.Context, namespace string, options metav1.ListOptions,
) ([]Workload, []error) {
	var (
		out      []Workload
		failures []error
	)

	deployments, err := c.clientset.AppsV1().Deployments(namespace).List(ctx, options)
	if err != nil {
		failures = append(failures, fmt.Errorf("listing deployments in %q: %w", namespace, err))
	} else {
		for i := range deployments.Items {
			out = append(out, fromDeployment(&deployments.Items[i]))
		}
	}

	statefulSets, err := c.clientset.AppsV1().StatefulSets(namespace).List(ctx, options)
	if err != nil {
		failures = append(failures, fmt.Errorf("listing statefulsets in %q: %w", namespace, err))
	} else {
		for i := range statefulSets.Items {
			out = append(out, fromStatefulSet(&statefulSets.Items[i]))
		}
	}

	daemonSets, err := c.clientset.AppsV1().DaemonSets(namespace).List(ctx, options)
	if err != nil {
		failures = append(failures, fmt.Errorf("listing daemonsets in %q: %w", namespace, err))
	} else {
		for i := range daemonSets.Items {
			out = append(out, fromDaemonSet(&daemonSets.Items[i]))
		}
	}

	return out, failures
}

// mutate fetches the workload's object, applies change to its pod template and
// updates it, using the right typed API for the kind.
func (c *Client) mutate(ctx context.Context, ref Ref, change func(template *corev1.PodTemplateSpec) error) error {
	switch ref.Kind {
	case KindDeployment:
		return mutateObject(ctx, c.clientset.AppsV1().Deployments(ref.Namespace), ref,
			func(obj *appsv1.Deployment) *corev1.PodTemplateSpec { return &obj.Spec.Template }, change)
	case KindStatefulSet:
		return mutateObject(ctx, c.clientset.AppsV1().StatefulSets(ref.Namespace), ref,
			func(obj *appsv1.StatefulSet) *corev1.PodTemplateSpec { return &obj.Spec.Template }, change)
	case KindDaemonSet:
		return mutateObject(ctx, c.clientset.AppsV1().DaemonSets(ref.Namespace), ref,
			func(obj *appsv1.DaemonSet) *corev1.PodTemplateSpec { return &obj.Spec.Template }, change)
	default:
		return fmt.Errorf("%w: %q", ErrUnsupportedKind, ref.Kind)
	}
}

// workloadAPI is the part of a typed workload client that mutateObject uses.
type workloadAPI[T any] interface {
	Get(ctx context.Context, name string, options metav1.GetOptions) (T, error)
	Update(ctx context.Context, obj T, options metav1.UpdateOptions) (T, error)
}

// mutateObject gets the object of ref through api, applies change to the pod
// template that template points at, and updates the object.
func mutateObject[T any](
	ctx context.Context,
	api workloadAPI[T],
	ref Ref,
	template func(obj T) *corev1.PodTemplateSpec,
	change func(template *corev1.PodTemplateSpec) error,
) error {
	obj, err := api.Get(ctx, ref.Name, metav1.GetOptions{}) //nolint:exhaustruct_v5
	if err != nil {
		return fmt.Errorf("failed to get %s: %w", ref, err)
	}

	if err := change(template(obj)); err != nil {
		return err
	}

	if _, err := api.Update(ctx, obj, metav1.UpdateOptions{}); err != nil { //nolint:exhaustruct_v5
		return fmt.Errorf("failed to update %s: %w", ref, err)
	}

	return nil
}
