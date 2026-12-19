package k8s

import (
	"context"
	"fmt"

	"github.com/1995parham/deities/internal/state"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const stateKey = "state.json"

// ConfigMapBackend keeps Deities' state in a ConfigMap, which survives pod
// restarts without needing a volume.
type ConfigMapBackend struct {
	client    *Client
	namespace string
	name      string
}

var _ state.Backend = (*ConfigMapBackend)(nil)

// ConfigMapBackend returns a state backend that stores its snapshot in the
// named ConfigMap, creating it on first save.
func (c *Client) ConfigMapBackend(namespace, name string) *ConfigMapBackend {
	return &ConfigMapBackend{client: c, namespace: namespace, name: name}
}

// Load implements state.Backend.
func (b *ConfigMapBackend) Load(ctx context.Context) (state.Snapshot, error) {
	configMap, err := b.client.clientset.CoreV1().ConfigMaps(b.namespace).Get(ctx, b.name, metav1.GetOptions{}) //nolint:exhaustruct_v5
	if apierrors.IsNotFound(err) {
		return state.Decode([]byte("{}"))
	}

	if err != nil {
		return state.Snapshot{}, fmt.Errorf("reading state ConfigMap %s/%s: %w", b.namespace, b.name, err)
	}

	data, ok := configMap.Data[stateKey]
	if !ok {
		return state.Decode([]byte("{}"))
	}

	return state.Decode([]byte(data))
}

// Save implements state.Backend.
func (b *ConfigMapBackend) Save(ctx context.Context, snapshot state.Snapshot) error {
	data, err := state.Encode(snapshot)
	if err != nil {
		return err
	}

	api := b.client.clientset.CoreV1().ConfigMaps(b.namespace)

	configMap, err := api.Get(ctx, b.name, metav1.GetOptions{}) //nolint:exhaustruct_v5
	if apierrors.IsNotFound(err) {
		_, err = api.Create(ctx, &corev1.ConfigMap{ //nolint:exhaustruct_v5
			ObjectMeta: metav1.ObjectMeta{Name: b.name, Namespace: b.namespace}, //nolint:exhaustruct_v5
			Data:       map[string]string{stateKey: string(data)},
		}, metav1.CreateOptions{}) //nolint:exhaustruct_v5
		if err != nil {
			return fmt.Errorf("creating state ConfigMap %s/%s: %w", b.namespace, b.name, err)
		}

		return nil
	}

	if err != nil {
		return fmt.Errorf("reading state ConfigMap %s/%s: %w", b.namespace, b.name, err)
	}

	if configMap.Data == nil {
		configMap.Data = map[string]string{}
	}

	configMap.Data[stateKey] = string(data)

	if _, err := api.Update(ctx, configMap, metav1.UpdateOptions{}); err != nil { //nolint:exhaustruct_v5
		return fmt.Errorf("updating state ConfigMap %s/%s: %w", b.namespace, b.name, err)
	}

	return nil
}
