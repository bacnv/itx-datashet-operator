package controller

import (
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

// runningPodsUsing returns names of Running pods in namespace that mount
// claimName. ponytail: linear scan over namespace pods; a cache field index
// is the upgrade path if namespaces grow past a few hundred pods.
func (r *DatasetReconciler) runningPodsUsing(ctx context.Context, namespace, claimName string) ([]string, error) {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(namespace)); err != nil {
		return nil, err
	}
	var names []string
	for _, p := range pods.Items {
		if p.Status.Phase != corev1.PodRunning {
			continue
		}
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claimName {
				names = append(names, p.Name)
				break
			}
		}
	}
	slices.Sort(names) // stable order so unchanged usage is a status no-op
	return names, nil
}

// mapPodToDatasets: PVC name == Dataset name by design, so a pod event maps
// straight to the Dataset with the claim's name.
func (r *DatasetReconciler) mapPodToDatasets(ctx context.Context, obj client.Object) []reconcile.Request {
	pod, ok := obj.(*corev1.Pod)
	if !ok {
		return nil
	}
	var reqs []reconcile.Request
	for _, v := range pod.Spec.Volumes {
		if v.PersistentVolumeClaim != nil {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: pod.Namespace, Name: v.PersistentVolumeClaim.ClaimName,
			}})
		}
	}
	return reqs
}

// mapSecretToDatasets re-reconciles Datasets referencing a changed user secret
// (credential rotation, design §6.2).
func (r *DatasetReconciler) mapSecretToDatasets(ctx context.Context, obj client.Object) []reconcile.Request {
	var dsList v1alpha1.DatasetList
	if err := r.List(ctx, &dsList, client.InNamespace(obj.GetNamespace())); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for _, d := range dsList.Items {
		if d.Spec.CredentialsSecret == obj.GetName() {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: d.Namespace, Name: d.Name,
			}})
		}
	}
	return reqs
}
