package orchestrator

import (
	"context"
	"fmt"
)

type K8sAdapter struct {
	namespace string
}

func NewK8sAdapter(namespace string) *K8sAdapter {
	return &K8sAdapter{
		namespace: namespace,
	}
}

func (k *K8sAdapter) RestartContainer(_ context.Context, podName string) error {
	if isSimulateEnabled() {
		return fmt.Errorf("%w: k8s restart simulated for pod %s in namespace %s", ErrSimulated, podName, k.namespace)
	}
	return fmt.Errorf("%w: kubernetes adapter has no cluster client configured for pod %q", ErrUnsupportedAction, podName)
}

func (k *K8sAdapter) ScaleService(_ context.Context, deploymentName string, replicas int) error {
	if isSimulateEnabled() {
		return fmt.Errorf("%w: k8s scale simulated for deployment %s (%d) in namespace %s", ErrSimulated, deploymentName, replicas, k.namespace)
	}
	return fmt.Errorf("%w: kubernetes adapter has no cluster client configured for deployment %q", ErrUnsupportedAction, deploymentName)
}
