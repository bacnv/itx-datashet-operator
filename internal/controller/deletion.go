package controller

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

const (
	requeuePVCGone = 5 * time.Second
	requeuePVGone  = 5 * time.Second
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
	key := ds.Namespace + "/" + ds.Name
	if len(pods) > 0 && !forced {
		shown := pods
		if len(shown) > usedByNameCap {
			shown = shown[:usedByNameCap]
		}
		msg := fmt.Sprintf(
			"in use by %d running pods: %v — waiting; add annotation %s=true to override",
			len(pods), shown, ForceDeleteAnnotation)

		var shouldEmit bool
		r.mu.Lock()
		if r.lastInUseMessage == nil {
			r.lastInUseMessage = make(map[string]string)
		}
		if r.lastInUseMessage[key] != msg {
			r.lastInUseMessage[key] = msg
			shouldEmit = true
		}
		r.mu.Unlock()

		if shouldEmit {
			r.Recorder.Event(ds, corev1.EventTypeWarning, "DatasetInUse", msg)
		}

		if err := r.setStatus(ctx, ds, v1alpha1.PhaseTerminating, msg); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueInUse}, nil
	}

	r.mu.Lock()
	if r.lastInUseMessage != nil {
		delete(r.lastInUseMessage, key)
	}
	r.mu.Unlock()

	// Fetch PVC and PV to check ownership and delete them.
	pvc := &corev1.PersistentVolumeClaim{}
	pvcErr := r.Get(ctx, types.NamespacedName{Namespace: ds.Namespace, Name: ds.Name}, pvc)
	pvcExists := pvcErr == nil
	if pvcErr != nil && !apierrors.IsNotFound(pvcErr) {
		return ctrl.Result{}, pvcErr
	}

	pv := &corev1.PersistentVolume{}
	pvErr := r.Get(ctx, types.NamespacedName{Name: PVName(ds)}, pv)
	pvExists := pvErr == nil
	if pvErr != nil && !apierrors.IsNotFound(pvErr) {
		return ctrl.Result{}, pvErr
	}

	sec := &corev1.Secret{}
	secErr := r.Get(ctx, types.NamespacedName{Namespace: ds.Namespace, Name: DriverSecretName(ds)}, sec)
	secExists := secErr == nil
	if secErr != nil && !apierrors.IsNotFound(secErr) {
		return ctrl.Result{}, secErr
	}

	// Determine if PVC is owned or foreign (if it exists)
	pvcOwned := false
	if pvcExists {
		pvcOwned = pvc.Annotations[AnnotationDatasetUID] == string(ds.UID)
	}

	// Determine if PV is owned or foreign (if it exists)
	pvOwned := false
	if pvExists {
		pvOwned = pv.Annotations[AnnotationDatasetUID] == string(ds.UID)
	}

	// Determine if Secret is owned or foreign (if it exists)
	secOwned := false
	if secExists {
		secOwned = sec.Annotations[AnnotationDatasetUID] == string(ds.UID)
	}

	// force-delete bypasses the drain entirely and removes the finalizer
	// immediately (design §6.5 escape hatch).
	if forced {
		controllerutil.RemoveFinalizer(ds, Finalizer)
		if err := r.Update(ctx, ds); err != nil {
			return ctrl.Result{}, err
		}
		r.mu.Lock()
		if r.lastInUseMessage != nil {
			delete(r.lastInUseMessage, key)
		}
		r.mu.Unlock()
		return ctrl.Result{}, nil
	}

	// Ordered drain (design §6.5): PVC → PV → Secret, each waited to NotFound
	// before the next child is touched, so a same-name recreate never races a
	// terminating child. Foreign children fall through to their real owner.

	// 1) PVC
	if pvcExists {
		if !pvcOwned {
			r.Recorder.Event(ds, corev1.EventTypeWarning, "ForeignPVC",
				fmt.Sprintf("skipping foreign PVC %s/%s with mismatched dataset UID", ds.Namespace, ds.Name))
		} else {
			if pvc.DeletionTimestamp == nil {
				if delErr := r.Delete(ctx, pvc); delErr != nil && !apierrors.IsNotFound(delErr) {
					return ctrl.Result{}, delErr
				}
			}
			if err := r.setStatus(ctx, ds, v1alpha1.PhaseTerminating, "waiting for PVC to be deleted"); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeuePVCGone}, nil
		}
	}

	// 2) PV (only reached once PVC is gone or foreign)
	if pvExists {
		if !pvOwned {
			r.Recorder.Event(ds, corev1.EventTypeWarning, "ForeignPV",
				fmt.Sprintf("skipping foreign PV %q with mismatched dataset UID", PVName(ds)))
		} else if pvcExists && !pvcOwned {
			// A foreign PVC still binds the owned PV — must not delete the PV
			// out from under it; wait for the foreign PVC to release it.
			r.Recorder.Event(ds, corev1.EventTypeWarning, "ForeignPVCBindsPV",
				fmt.Sprintf("cannot delete owned PV %q while foreign PVC %s/%s binds it", PVName(ds), ds.Namespace, ds.Name))
			if err := r.setStatus(ctx, ds, v1alpha1.PhaseTerminating, "waiting for foreign PVC to release PV"); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeuePVGone}, nil
		} else {
			if pv.DeletionTimestamp == nil {
				if delErr := r.Delete(ctx, pv); delErr != nil && !apierrors.IsNotFound(delErr) {
					return ctrl.Result{}, delErr
				}
			}
			if err := r.setStatus(ctx, ds, v1alpha1.PhaseTerminating, "waiting for PV to be deleted"); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeuePVGone}, nil
		}
	}

	// 3) driver Secret (only reached once PV is gone or foreign)
	if secExists {
		if !secOwned {
			r.Recorder.Event(ds, corev1.EventTypeWarning, "ForeignSecret",
				fmt.Sprintf("skipping foreign Secret %s/%s with mismatched dataset UID", ds.Namespace, DriverSecretName(ds)))
		} else {
			if sec.DeletionTimestamp == nil {
				if delErr := r.Delete(ctx, sec); delErr != nil && !apierrors.IsNotFound(delErr) {
					return ctrl.Result{}, delErr
				}
			}
			if err := r.setStatus(ctx, ds, v1alpha1.PhaseTerminating, "waiting for driver Secret to be deleted"); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeuePVCGone}, nil
		}
	}

	// 4) Every owned child is gone (or was foreign and skipped). Drop the
	//    finalizer so the Dataset CR disappears. Foreign resources remain
	//    untouched for their real owner.
	controllerutil.RemoveFinalizer(ds, Finalizer)
	if err := r.Update(ctx, ds); err != nil {
		return ctrl.Result{}, err
	}
	r.mu.Lock()
	if r.lastInUseMessage != nil {
		delete(r.lastInUseMessage, key)
	}
	r.mu.Unlock()
	return ctrl.Result{}, nil
}
