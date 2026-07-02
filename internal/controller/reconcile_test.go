package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

// T1: Dataset → driver Secret + PV + PVC created; Bound → Ready.
func TestHappyPath(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "train")
	r := newReconciler()

	reconcileOnce(t, r, ns, "train")

	sec := &corev1.Secret{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "train-csi"}, sec); err != nil {
		t.Fatalf("driver secret not created: %v", err)
	}
	if string(sec.Data["endpoint"]) != "https://s3.example.com" {
		t.Fatalf("driver secret endpoint = %q", sec.Data["endpoint"])
	}
	pv := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: ns + "-train"}, pv); err != nil {
		t.Fatalf("PV not created: %v", err)
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "train"}, pvc); err != nil {
		t.Fatalf("PVC not created: %v", err)
	}
	if len(pvc.OwnerReferences) == 0 || pvc.OwnerReferences[0].Kind != "Dataset" {
		t.Fatalf("PVC ownerReferences = %+v", pvc.OwnerReferences)
	}

	// Before binding: Pending.
	if ds := getDS(t, ns, "train"); ds.Status.Phase != v1alpha1.PhasePending {
		t.Fatalf("phase before bind = %q, want Pending", ds.Status.Phase)
	}

	bindPVC(t, ns, "train")
	reconcileOnce(t, r, ns, "train")

	ds := getDS(t, ns, "train")
	if ds.Status.Phase != v1alpha1.PhaseReady {
		t.Fatalf("phase = %q (%s), want Ready", ds.Status.Phase, ds.Status.Message)
	}
	if ds.Status.PVCName != "train" {
		t.Fatalf("pvcName = %q", ds.Status.PVCName)
	}
	// Finalizer must be present for deletion flow.
	found := false
	for _, f := range ds.Finalizers {
		if f == Finalizer {
			found = true
		}
	}
	if !found {
		t.Fatalf("finalizer missing: %v", ds.Finalizers)
	}
}
