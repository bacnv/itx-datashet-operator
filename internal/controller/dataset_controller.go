package controller

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

const (
	requeueSecret      = 30 * time.Second
	requeueTerminating = 15 * time.Second
	requeueInUse       = 15 * time.Second
	pvcPendingTimeout  = 5 * time.Minute
)

// +kubebuilder:rbac:groups=itxom.com,resources=datasets,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=itxom.com,resources=datasets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=itxom.com,resources=datasets/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=persistentvolumes,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;create;update;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

type DatasetReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder

	mu               sync.RWMutex
	lastInUseMessage map[string]string
}

func (r *DatasetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ds := &v1alpha1.Dataset{}
	if err := r.Get(ctx, req.NamespacedName, ds); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !ds.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, ds)
	}

	if !controllerutil.ContainsFinalizer(ds, Finalizer) {
		controllerutil.AddFinalizer(ds, Finalizer)
		if err := r.Update(ctx, ds); err != nil {
			return ctrl.Result{}, err
		}
	}

	if err := v1alpha1.ValidateSpec(ds); err != nil {
		return ctrl.Result{}, r.setStatus(ctx, ds, v1alpha1.PhaseFailed, err.Error())
	}

	creds := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Namespace: ds.Namespace, Name: ds.Spec.CredentialsSecret}, creds)
	if apierrors.IsNotFound(err) {
		if err := r.setStatus(ctx, ds, v1alpha1.PhasePending,
			fmt.Sprintf("Waiting for secret %q", ds.Spec.CredentialsSecret)); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueSecret}, nil
	} else if err != nil {
		return ctrl.Result{}, err
	}
	if len(creds.Data["accessKeyID"]) == 0 || len(creds.Data["secretAccessKey"]) == 0 {
		return ctrl.Result{}, r.setStatus(ctx, ds, v1alpha1.PhaseFailed,
			fmt.Sprintf("secret %q must contain accessKeyID and secretAccessKey", ds.Spec.CredentialsSecret))
	}

	if failMsg, err := r.ensureDriverSecret(ctx, ds, creds); err != nil {
		return ctrl.Result{}, err
	} else if failMsg != "" {
		return ctrl.Result{}, r.setStatus(ctx, ds, v1alpha1.PhaseFailed, failMsg)
	}

	if res, failMsg, err := r.ensurePV(ctx, ds); err != nil {
		return ctrl.Result{}, err
	} else if failMsg != "" {
		return ctrl.Result{}, r.setStatus(ctx, ds, v1alpha1.PhaseFailed, failMsg)
	} else if res != nil {
		if err := r.setStatus(ctx, ds, v1alpha1.PhasePending,
			"waiting for previous PV to finish terminating"); err != nil {
			return ctrl.Result{}, err
		}
		return *res, nil
	}

	res, failMsg, err := r.ensurePVC(ctx, ds)
	if err != nil {
		return ctrl.Result{}, err
	}
	if failMsg != "" {
		return ctrl.Result{}, r.setStatus(ctx, ds, v1alpha1.PhaseFailed, failMsg)
	}
	if res != nil { // waiting on terminating PVC
		if err := r.setStatus(ctx, ds, v1alpha1.PhasePending,
			"waiting for previous PVC to finish terminating"); err != nil {
			return ctrl.Result{}, err
		}
		return *res, nil
	}

	return r.syncStatusFromPVC(ctx, ds)
}

// ensureDriverSecret returns a non-empty failMsg when refusing to adopt a
// foreign driver Secret (same name but dataset-uid mismatch/missing).
// It performs a Get before any write so a foreign Secret is never mutated.
func (r *DatasetReconciler) ensureDriverSecret(ctx context.Context, ds *v1alpha1.Dataset, creds *corev1.Secret) (string, error) {
	desired := BuildDriverSecret(ds, creds)
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Namespace: ds.Namespace, Name: DriverSecretName(ds)}, existing)
	if apierrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(ds, desired, r.Scheme); err != nil {
			return "", err
		}
		return "", r.Create(ctx, desired)
	}
	if err != nil {
		return "", err
	}
	if existing.Annotations[AnnotationDatasetUID] != string(ds.UID) {
		return fmt.Sprintf("refusing to adopt foreign driver Secret %q", DriverSecretName(ds)), nil
	}
	// Owned: reflect current credentials and re-apply ownerRef/labels/annotations
	// (recovers a partial write or a stale ownerRef after a restore). Write only
	// on real drift: every Update fires the Owns(Secret) watch and requeues.
	before := existing.DeepCopy()
	existing.Data = map[string][]byte{}
	for k, v := range desired.StringData {
		existing.Data[k] = []byte(v)
	}
	existing.Labels = desired.Labels
	existing.Annotations = desired.Annotations
	if err := controllerutil.SetControllerReference(ds, existing, r.Scheme); err != nil {
		return "", err
	}
	if equality.Semantic.DeepEqual(before, existing) {
		return "", nil
	}
	return "", r.Update(ctx, existing)
}

// ensurePV returns (requeueResult, failMsg, err):
//   - requeueResult non-nil: previous PV still terminating, wait
//   - failMsg non-empty: foreign PV, refuse
func (r *DatasetReconciler) ensurePV(ctx context.Context, ds *v1alpha1.Dataset) (*ctrl.Result, string, error) {
	pv := &corev1.PersistentVolume{}
	err := r.Get(ctx, types.NamespacedName{Name: PVName(ds)}, pv)
	if apierrors.IsNotFound(err) {
		return nil, "", r.Create(ctx, BuildPV(ds))
	}
	if err != nil {
		return nil, "", err
	}
	if pv.DeletionTimestamp != nil {
		return &ctrl.Result{RequeueAfter: requeueTerminating}, "", nil
	}
	if pv.Annotations[AnnotationDatasetUID] != string(ds.UID) {
		return nil, fmt.Sprintf("refusing to adopt foreign PV %q", PVName(ds)), nil
	}
	return nil, "", nil
}

// ensurePVC returns (requeueResult, failMsg, err):
//   - requeueResult non-nil: previous PVC still terminating, wait
//   - failMsg non-empty: foreign PVC, refuse
func (r *DatasetReconciler) ensurePVC(ctx context.Context, ds *v1alpha1.Dataset) (*ctrl.Result, string, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	err := r.Get(ctx, types.NamespacedName{Namespace: ds.Namespace, Name: ds.Name}, pvc)
	if apierrors.IsNotFound(err) {
		desired := BuildPVC(ds)
		if err := controllerutil.SetControllerReference(ds, desired, r.Scheme); err != nil {
			return nil, "", err
		}
		return nil, "", r.Create(ctx, desired)
	}
	if err != nil {
		return nil, "", err
	}
	// Terminating check FIRST: a same-name PVC left by a deleted Dataset has a
	// stale owner UID and must be waited out, not refused (design §6.3, fixes
	// Datashim same-name-recreate pain).
	if pvc.DeletionTimestamp != nil {
		return &ctrl.Result{RequeueAfter: requeueTerminating}, "", nil
	}
	// Ownership is determined by the itxom.com/dataset-uid annotation stamped
	// at create time (design §6.1), matching ensurePV/ensureDriverSecret. A
	// PVC whose annotation matches this Dataset is owned — re-apply labels and
	// ownerRef to recover a partial write or a stale ownerRef after a restore.
	// A PVC with a mismatched/missing annotation is foreign and must never be
	// mutated, even if it happens to carry an ownerRef to this Dataset.
	if pvc.Annotations[AnnotationDatasetUID] != string(ds.UID) {
		return nil, fmt.Sprintf("refusing to adopt foreign PVC %q", ds.Name), nil
	}
	before := pvc.DeepCopy()
	if err := controllerutil.SetControllerReference(ds, pvc, r.Scheme); err != nil {
		return nil, "", err
	}
	desired := BuildPVC(ds)
	// Merge, don't replace: the PV controller adds its own annotations
	// (pv.kubernetes.io/bind-completed, ...) and must keep them.
	if pvc.Labels == nil {
		pvc.Labels = map[string]string{}
	}
	maps.Copy(pvc.Labels, desired.Labels)
	if pvc.Annotations == nil {
		pvc.Annotations = map[string]string{}
	}
	maps.Copy(pvc.Annotations, desired.Annotations)
	if equality.Semantic.DeepEqual(before, pvc) {
		return nil, "", nil
	}
	return nil, "", r.Update(ctx, pvc)
}

func (r *DatasetReconciler) syncStatusFromPVC(ctx context.Context, ds *v1alpha1.Dataset) (ctrl.Result, error) {
	pvc := &corev1.PersistentVolumeClaim{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: ds.Namespace, Name: ds.Name}, pvc); err != nil {
		return ctrl.Result{}, err
	}
	switch pvc.Status.Phase {
	case corev1.ClaimBound:
		return ctrl.Result{}, r.setStatus(ctx, ds, v1alpha1.PhaseReady, "")
	case corev1.ClaimLost:
		return ctrl.Result{}, r.setStatus(ctx, ds, v1alpha1.PhaseFailed, "PVC is Lost")
	default: // Pending
		if time.Since(pvc.CreationTimestamp.Time) > pvcPendingTimeout {
			// ponytail: message points at kubectl describe instead of copying
			// events into status; add event mirroring if users ask for it.
			return ctrl.Result{}, r.setStatus(ctx, ds, v1alpha1.PhaseFailed,
				fmt.Sprintf("PVC Pending for more than %s — check `kubectl describe pvc %s -n %s` (StorageClass/CSI driver)",
					pvcPendingTimeout, ds.Name, ds.Namespace))
		}
		if err := r.setStatus(ctx, ds, v1alpha1.PhasePending, "PVC not bound yet"); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: requeueSecret}, nil
	}
}

func (r *DatasetReconciler) setStatus(ctx context.Context, ds *v1alpha1.Dataset, phase, message string) error {
	pods, err := r.runningPodsUsing(ctx, ds.Namespace, ds.Name)
	if err != nil {
		return err
	}
	want := v1alpha1.DatasetStatus{
		Phase: phase, Message: message, PVCName: ds.Name, UsedByCount: len(pods),
		LastUpdated: ds.Status.LastUpdated,
	}
	if len(pods) > usedByNameCap {
		pods = pods[:usedByNameCap]
	}
	if len(pods) > 0 {
		want.UsedBy = pods
	}
	// Semantic no-op: skip the write. LastUpdated marks the last real change;
	// bumping it every reconcile re-triggers the For(Dataset) watch forever.
	if equality.Semantic.DeepEqual(ds.Status, want) {
		return nil
	}
	want.LastUpdated = metav1.Now()
	ds.Status = want
	return r.Status().Update(ctx, ds)
}

func (r *DatasetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.Dataset{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Owns(&corev1.Secret{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.mapPodToDatasets)).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.mapSecretToDatasets)).
		Complete(r)
}
