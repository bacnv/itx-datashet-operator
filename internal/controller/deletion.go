package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

// reconcileDelete implements design §6.5: warn while in use (unless forced),
// then delete the cluster-scoped PV and drop the finalizer. Idempotent —
// safe to resume after operator restarts mid-delete.
func (r *DatasetReconciler) reconcileDelete(ctx context.Context, ds *v1alpha1.Dataset) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(ds, Finalizer) {
		return ctrl.Result{}, nil
	}

	forced := ds.Annotations[ForceDeleteAnnotation] == "true"
	pods, err := r.runningPodsUsing(ctx, ds.Namespace, ds.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(pods) > 0 && !forced {
		shown := pods
		if len(shown) > usedByNameCap {
			shown = shown[:usedByNameCap]
		}
		msg := fmt.Sprintf(
			"in use by %d running pods: %v — waiting; add annotation %s=true to override",
			len(pods), shown, ForceDeleteAnnotation)
		r.Recorder.Event(ds, corev1.EventTypeWarning, "DatasetInUse", msg)
		if err := r.setStatus(ctx, ds, v1alpha1.PhaseTerminating, msg); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueInUse}, nil
	}

	pv := &corev1.PersistentVolume{}
	err = r.Get(ctx, types.NamespacedName{Name: PVName(ds)}, pv)
	if err == nil {
		if delErr := r.Delete(ctx, pv); delErr != nil && !apierrors.IsNotFound(delErr) {
			return ctrl.Result{}, delErr
		}
	} else if !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}

	controllerutil.RemoveFinalizer(ds, Finalizer)
	return ctrl.Result{}, r.Update(ctx, ds)
}
