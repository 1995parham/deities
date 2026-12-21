package k8s

import (
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var (
	ErrImagePullPolicyNotAlways = errors.New("container does not have imagePullPolicy set to Always")
	ErrUnsupportedKind          = errors.New("unsupported workload kind")
	ErrContainerNotFound        = errors.New("container not found")
)

// Kind is a kind of workload that Deities can restart.
type Kind string

const (
	KindDeployment  Kind = "Deployment"
	KindStatefulSet Kind = "StatefulSet"
	KindDaemonSet   Kind = "DaemonSet"
)

// Kinds lists every supported kind.
func Kinds() []Kind { return []Kind{KindDeployment, KindStatefulSet, KindDaemonSet} }

// ParseKind returns the Kind for a configured name; the empty string means
// Deployment, which is what every pre-existing configuration meant.
func ParseKind(name string) (Kind, error) {
	if name == "" {
		return KindDeployment, nil
	}

	for _, kind := range Kinds() {
		if string(kind) == name {
			return kind, nil
		}
	}

	return "", fmt.Errorf("%w: %q", ErrUnsupportedKind, name)
}

// Ref identifies one workload.
type Ref struct {
	Kind      Kind
	Namespace string
	Name      string
}

func (r Ref) String() string {
	return fmt.Sprintf("%s/%s/%s", r.Kind, r.Namespace, r.Name)
}

// Workload is the part of a Deployment, StatefulSet or DaemonSet that Deities
// reads, independent of which of the three it is.
type Workload struct {
	Ref

	Labels      map[string]string
	Annotations map[string]string
	Selector    *metav1.LabelSelector
	Containers  []corev1.Container
	// PullSecrets are the names of the pod template's imagePullSecrets.
	PullSecrets []string
}

// Container returns the named container.
func (w Workload) Container(name string) (corev1.Container, error) {
	for _, container := range w.Containers {
		if container.Name == name {
			return container, nil
		}
	}

	return corev1.Container{}, fmt.Errorf("%w: %s in %s", ErrContainerNotFound, name, w.Ref)
}

type ContainerNotFoundError struct {
	Container string
	Namespace string
	Name      string
}

func (err ContainerNotFoundError) Error() string {
	return fmt.Sprintf(
		"container %s not found in %s/%s or no ready running pods found",
		err.Container,
		err.Namespace,
		err.Name,
	)
}

// ErrRolloutFailed is returned by WaitRollout when the workload reports that it
// cannot make progress, or does not finish in time.
var ErrRolloutFailed = errors.New("rollout failed")
