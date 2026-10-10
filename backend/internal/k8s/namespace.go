package k8s

import (
	"context"
	"sort"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ListNamespaces reads current, usable namespaces without modifying the cluster.
func ListNamespaces(ctx context.Context, kubeconfig []byte) ([]string, error) {
	client, err := newClientset(kubeconfig)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0)
	opts := metav1.ListOptions{Limit: 500}
	for {
		page, err := client.CoreV1().Namespaces().List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, ns := range page.Items {
			if ns.DeletionTimestamp == nil && ns.Status.Phase == corev1.NamespaceActive {
				names = append(names, ns.Name)
			}
		}
		if page.Continue == "" {
			break
		}
		opts.Continue = page.Continue
	}
	sort.Strings(names)
	return names, nil
}
