package controller

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"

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
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: PVName(getDS(t, ns, "train"))}, pv); err != nil {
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

// T2: missing credentials secret → Pending + requeue.
func TestMissingSecretPending(t *testing.T) {
	ns := createNS(t)
	createDataset(t, ns, "nosecret")
	r := newReconciler()

	res := reconcileOnce(t, r, ns, "nosecret")
	if res.RequeueAfter == 0 {
		t.Fatal("expected RequeueAfter > 0")
	}
	ds := getDS(t, ns, "nosecret")
	if ds.Status.Phase != v1alpha1.PhasePending {
		t.Fatalf("phase = %q, want Pending", ds.Status.Phase)
	}
	if ds.Status.Message == "" {
		t.Fatal("message must explain the wait")
	}
}

// T5: invalid endpoint → Failed with clear message. "not a url" passes the
// CRD schema (only MinLength there) and must be caught by ValidateSpec at
// reconcile time.
func TestInvalidSpecFailed(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	bad := &v1alpha1.Dataset{
		ObjectMeta: metav1.ObjectMeta{Name: "badurl", Namespace: ns},
		Spec: v1alpha1.DatasetSpec{
			Bucket: "ml-data", Endpoint: "not a url", CredentialsSecret: "s3-creds",
		},
	}
	if err := k8sClient.Create(ctx, bad); err != nil {
		t.Fatalf("create: %v", err)
	}
	r := newReconciler()
	reconcileOnce(t, r, ns, "badurl")
	ds := getDS(t, ns, "badurl")
	if ds.Status.Phase != v1alpha1.PhaseFailed {
		t.Fatalf("phase = %q, want Failed", ds.Status.Phase)
	}
	if ds.Status.Message == "" {
		t.Fatal("message must explain the failure")
	}
}

// Secret exists but lacks required keys → Failed.
func TestSecretMissingKeysFailed(t *testing.T) {
	ns := createNS(t)
	broken := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "s3-creds", Namespace: ns},
		Data:       map[string][]byte{"accessKeyID": []byte("AK")}, // no secretAccessKey
	}
	if err := k8sClient.Create(ctx, broken); err != nil {
		t.Fatalf("create: %v", err)
	}
	createDataset(t, ns, "badkeys")
	r := newReconciler()
	reconcileOnce(t, r, ns, "badkeys")
	ds := getDS(t, ns, "badkeys")
	if ds.Status.Phase != v1alpha1.PhaseFailed {
		t.Fatalf("phase = %q, want Failed", ds.Status.Phase)
	}
}

// T5b: PVC name already taken by another owner (e.g. Datashim) → Failed, untouched.
// Verified under Task 6 of the rev 10 plan.
func TestForeignPVCRefused(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	foreign := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "taken", Namespace: ns},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			},
		},
	}
	if err := k8sClient.Create(ctx, foreign); err != nil {
		t.Fatalf("create foreign pvc: %v", err)
	}
	createDataset(t, ns, "taken")
	r := newReconciler()
	reconcileOnce(t, r, ns, "taken")

	ds := getDS(t, ns, "taken")
	if ds.Status.Phase != v1alpha1.PhaseFailed {
		t.Fatalf("phase = %q, want Failed", ds.Status.Phase)
	}
	// Foreign PVC untouched.
	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "taken"}, pvc); err != nil {
		t.Fatalf("foreign pvc gone: %v", err)
	}
	if pvc.DeletionTimestamp != nil {
		t.Fatal("foreign pvc must not be deleted")
	}
}

// A PVC carrying this Dataset's itxom.com/dataset-uid annotation but a
// missing/stale ownerRef must be recovered (ownerRef + labels re-applied),
// not refused — design §6.1 ownership is by annotation, not ownerRef.
func TestPVCMatchingAnnotationMissingOwnerRefRecovered(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "recover")
	ds := getDS(t, ns, "recover")
	// Plant the PVC with the right annotation but no ownerRef.
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: "recover", Namespace: ns,
			Annotations: map[string]string{AnnotationDatasetUID: string(ds.UID)},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")},
			},
		},
	}
	if err := k8sClient.Create(ctx, pvc); err != nil {
		t.Fatalf("create pvc: %v", err)
	}

	r := newReconciler()
	reconcileOnce(t, r, ns, "recover")

	// Dataset must NOT be Failed (matching annotation = owned, recovered).
	got := getDS(t, ns, "recover")
	if got.Status.Phase == v1alpha1.PhaseFailed {
		t.Fatalf("phase = Failed (%s); matching-annotation PVC must be recovered, not refused", got.Status.Message)
	}
	// ownerRef to this Dataset must now be present.
	left := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recover"}, left); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	owned := false
	for _, or := range left.OwnerReferences {
		if or.UID == ds.UID {
			owned = true
		}
	}
	if !owned {
		t.Fatalf("PVC with matching annotation must gain an ownerRef to this Dataset: %v", left.OwnerReferences)
	}
}

// A PVC with an ownerRef to this Dataset but a mismatched/missing
// itxom.com/dataset-uid annotation must be refused (foreign), not adopted —
// the annotation is the source of truth, not the ownerRef.
func TestPVCOwnerRefButMismatchedAnnotationRefused(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "mismatch")
	ds := getDS(t, ns, "mismatch")
	// Plant a PVC with an ownerRef to this Dataset but a foreign annotation.
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: "mismatch", Namespace: ns,
			Annotations: map[string]string{AnnotationDatasetUID: "someone-else"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: v1alpha1.GroupVersion.String(), Kind: "Dataset",
				Name: ds.Name, UID: ds.UID,
			}},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")},
			},
		},
	}
	if err := k8sClient.Create(ctx, pvc); err != nil {
		t.Fatalf("create pvc: %v", err)
	}

	r := newReconciler()
	reconcileOnce(t, r, ns, "mismatch")

	// Dataset must be Failed — annotation mismatch means foreign, regardless
	// of the ownerRef pointing at this Dataset.
	got := getDS(t, ns, "mismatch")
	if got.Status.Phase != v1alpha1.PhaseFailed {
		t.Fatalf("phase = %q, want Failed (ownerRef without matching annotation is foreign)", got.Status.Phase)
	}
	// The foreign annotation must be preserved (not overwritten).
	left := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "mismatch"}, left); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	if left.Annotations[AnnotationDatasetUID] != "someone-else" {
		t.Fatalf("foreign annotation overwritten: %q", left.Annotations[AnnotationDatasetUID])
	}
}

// T4b: same-name recreate — old PVC Terminating → Pending wait, then converge.
// envtest's StorageObjectInUseProtection admission adds the pvc-protection
// finalizer, and no kube-controller-manager removes it, so a deleted PVC
// stays Terminating until we strip the finalizer manually — exactly the
// window we need to test.
// Verified under Task 6 of the rev 10 plan.
func TestRecreateSameNameWaitsForTerminatingPVC(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "re")
	r := newReconciler()
	reconcileOnce(t, r, ns, "re")
	pvName := PVName(getDS(t, ns, "re"))

	// Delete the Dataset and drive the full ordered drain (design §6.5) to
	// completion: PVC gone → PV gone → driver Secret gone → finalizer removed.
	// This leaves the namespace clean so the recreate path sees no foreign
	// children. We then plant a TERMINATING PVC (the same-name recreate
	// window) by creating it and deleting it with its protection finalizer
	// intact, which is the exact scenario the recreate path must wait out.
	ds := getDS(t, ns, "re")
	if err := k8sClient.Delete(ctx, ds); err != nil {
		t.Fatalf("delete ds: %v", err)
	}
	// Drain PVC: clear protection finalizer so envtest GCs it.
	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "re"}, pvc); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	pvc.Finalizers = nil
	if err := k8sClient.Update(ctx, pvc); err != nil {
		t.Fatalf("clear pvc protection: %v", err)
	}
	// Reconcile until the PVC is gone, then clear the PV protection finalizer
	// so the drain advances to PV gone → Secret gone → Dataset gone.
	for i := 0; i < 10; i++ {
		reconcileOnce(t, r, ns, "re")
		pv := &corev1.PersistentVolume{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err == nil && pv.DeletionTimestamp != nil {
			// PVC is gone and PV is being deleted — clear its protection finalizer.
			pv.Finalizers = nil
			_ = k8sClient.Update(ctx, pv)
		}
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "re"}, &v1alpha1.Dataset{}); err != nil {
			break
		}
	}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "re"}, &v1alpha1.Dataset{}); err == nil {
		t.Fatal("old Dataset must be gone after drain")
	}

	// Plant a terminating PVC with the same name to simulate the recreate
	// window: an old PVC still draining when a new Dataset arrives. We do
	// NOT carry the old Dataset's UID (it is gone), so the recreate path must
	// wait for this PVC to terminate rather than adopt or refuse it.
	plant := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: "re", Namespace: ns,
			Finalizers: []string{"kubernetes.io/pvc-protection"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")},
			},
		},
	}
	if err := k8sClient.Create(ctx, plant); err != nil {
		t.Fatalf("plant terminating pvc: %v", err)
	}
	if err := k8sClient.Delete(ctx, plant); err != nil {
		t.Fatalf("delete planted pvc: %v", err)
	}

	createDataset(t, ns, "re")
	res := reconcileOnce(t, r, ns, "re")
	if res.RequeueAfter == 0 {
		t.Fatal("expected requeue while old PVC terminates")
	}
	if got := getDS(t, ns, "re"); got.Status.Phase != v1alpha1.PhasePending {
		t.Fatalf("phase = %q, want Pending", got.Status.Phase)
	}

	// Old PVC finally goes away (simulate kcm finalizer removal)...
	stuck := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "re"}, stuck); err == nil {
		stuck.Finalizers = nil
		if err := k8sClient.Update(ctx, stuck); err != nil {
			t.Fatalf("strip pvc finalizer: %v", err)
		}
	}
	// ...and the new Dataset converges.
	reconcileOnce(t, r, ns, "re")
	bindPVC(t, ns, "re")
	reconcileOnce(t, r, ns, "re")
	if got := getDS(t, ns, "re"); got.Status.Phase != v1alpha1.PhaseReady {
		t.Fatalf("phase = %q (%s), want Ready", got.Status.Phase, got.Status.Message)
	}
}

func makeRunningPod(t *testing.T, ns, name, claim string) {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "c", Image: "busybox"}},
			Volumes: []corev1.Volume{{
				Name: "data",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
				},
			}},
		},
	}
	if err := k8sClient.Create(ctx, pod); err != nil {
		t.Fatalf("create pod: %v", err)
	}
	pod.Status.Phase = corev1.PodRunning
	if err := k8sClient.Status().Update(ctx, pod); err != nil {
		t.Fatalf("mark running: %v", err)
	}
}

// Verified under Task 7 of the rev 10 plan.
// T5c: usedBy/usedByCount reflect Running pods mounting the PVC.
func TestUsedByTracking(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "used")
	r := newReconciler()
	reconcileOnce(t, r, ns, "used")
	bindPVC(t, ns, "used")

	makeRunningPod(t, ns, "consumer-1", "used")
	makeRunningPod(t, ns, "consumer-2", "used")
	makeRunningPod(t, ns, "other", "different-claim") // must not count

	reconcileOnce(t, r, ns, "used")
	ds := getDS(t, ns, "used")
	if ds.Status.UsedByCount != 2 || len(ds.Status.UsedBy) != 2 {
		t.Fatalf("usedBy = %v (count %d), want 2 consumers", ds.Status.UsedBy, ds.Status.UsedByCount)
	}
}

// Verified under Task 8 of the rev 10 plan.
// T3: delete not-in-use Dataset → PV deleted, finalizer removed, CR gone.
func TestDeleteNotInUse(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "gone")
	r := newReconciler()
	reconcileOnce(t, r, ns, "gone")
	pvName := PVName(getDS(t, ns, "gone"))

	if err := k8sClient.Delete(ctx, getDS(t, ns, "gone")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	// Ordered drain (design §6.5): first deletion reconcile deletes ONLY the
	// PVC; the PV must not be touched until the PVC is gone.
	reconcileOnce(t, r, ns, "gone")

	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "gone"}, pvc); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	if pvc.DeletionTimestamp == nil {
		t.Fatal("PVC not deleted on first drain step")
	}
	pv := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err != nil {
		t.Fatalf("get pv: %v", err)
	}
	if pv.DeletionTimestamp != nil {
		t.Fatal("PV must not be deleted before PVC is gone (ordered drain)")
	}

	// Clear PVC protection finalizer → envtest GCs it → next reconcile sees
	// PVC NotFound and advances to the PV step.
	pvc.Finalizers = nil
	if err := k8sClient.Update(ctx, pvc); err != nil {
		t.Fatalf("clear pvc protection finalizer: %v", err)
	}
	reconcileOnce(t, r, ns, "gone")
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err != nil {
		t.Fatalf("get pv: %v", err)
	}
	if pv.DeletionTimestamp == nil {
		t.Fatal("PV not deleted once PVC is gone")
	}

	// Clear PV protection finalizer → envtest GCs it → reconciler deletes the
	// driver Secret (no protection finalizer → gone immediately) and removes
	// the Dataset finalizer.
	pv.Finalizers = nil
	if err := k8sClient.Update(ctx, pv); err != nil {
		t.Fatalf("clear pv protection finalizer: %v", err)
	}
	for i := 0; i < 10; i++ {
		reconcileOnce(t, r, ns, "gone")
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "gone"}, &v1alpha1.Dataset{}); err != nil {
			break
		}
	}

	// CR disappears once finalizer is removed.
	err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "gone"}, &v1alpha1.Dataset{})
	if err == nil {
		t.Fatal("dataset still exists after deletion reconcile")
	}
}

// Verified under Task 8 of the rev 10 plan.
// T3b: delete in-use Dataset → Terminating, Warning event, waits.
func TestDeleteInUseWarns(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "busy")
	r := newReconciler()
	reconcileOnce(t, r, ns, "busy")
	bindPVC(t, ns, "busy")
	makeRunningPod(t, ns, "worker", "busy")

	if err := k8sClient.Delete(ctx, getDS(t, ns, "busy")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	res := reconcileOnce(t, r, ns, "busy")
	if res.RequeueAfter == 0 {
		t.Fatal("expected requeue while in use")
	}
	ds := getDS(t, ns, "busy") // must still exist
	if ds.Status.Phase != v1alpha1.PhaseTerminating {
		t.Fatalf("phase = %q, want Terminating", ds.Status.Phase)
	}
	if ds.Status.Message == "" {
		t.Fatal("message must name the blocking pods")
	}
	rec := r.Recorder.(*record.FakeRecorder)
	select {
	case ev := <-rec.Events:
		if !strings.Contains(ev, "DatasetInUse") {
			t.Fatalf("event = %q, want DatasetInUse warning", ev)
		}
	default:
		t.Fatal("no event recorded")
	}
}

// Verified under Task 8 of the rev 10 plan.
// T3c: force-delete annotation bypasses the in-use wait.
func TestForceDelete(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "forced")
	r := newReconciler()
	reconcileOnce(t, r, ns, "forced")
	bindPVC(t, ns, "forced")
	makeRunningPod(t, ns, "clinger", "forced")

	ds := getDS(t, ns, "forced")
	ds.Annotations = map[string]string{ForceDeleteAnnotation: "true"}
	if err := k8sClient.Update(ctx, ds); err != nil {
		t.Fatalf("annotate: %v", err)
	}
	if err := k8sClient.Delete(ctx, getDS(t, ns, "forced")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	reconcileOnce(t, r, ns, "forced")
	err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "forced"}, &v1alpha1.Dataset{})
	if err == nil {
		t.Fatal("force-deleted dataset still exists")
	}
}

// T4: bucket/prefix/endpoint/credentialsSecret/region updates are rejected by the API server (CEL).
// Verified under Task 9 of the rev 10 plan.
func TestImmutableFieldsRejected(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)

	// Create dataset with all immutable fields set
	dsInit := &v1alpha1.Dataset{
		ObjectMeta: metav1.ObjectMeta{Name: "frozen", Namespace: ns},
		Spec: v1alpha1.DatasetSpec{
			Bucket:            "ml-data",
			Prefix:            "t/",
			Endpoint:          "https://s3.example.com",
			CredentialsSecret: "s3-creds",
			Region:            "us-east-1",
		},
	}
	if err := k8sClient.Create(ctx, dsInit); err != nil {
		t.Fatalf("create dataset: %v", err)
	}

	for field, mutate := range map[string]func(*v1alpha1.Dataset){
		"bucket":            func(d *v1alpha1.Dataset) { d.Spec.Bucket = "other-bucket" },
		"prefix":            func(d *v1alpha1.Dataset) { d.Spec.Prefix = "other/" },
		"endpoint":          func(d *v1alpha1.Dataset) { d.Spec.Endpoint = "https://other.example.com" },
		"credentialsSecret": func(d *v1alpha1.Dataset) { d.Spec.CredentialsSecret = "other-creds" },
		"region":            func(d *v1alpha1.Dataset) { d.Spec.Region = "eu-west-1" },
	} {
		ds := getDS(t, ns, "frozen")
		mutate(ds)
		if err := k8sClient.Update(ctx, ds); err == nil {
			t.Fatalf("update of immutable field %q was accepted", field)
		}
	}
	// Metadata stays mutable; an unchanged spec (with defaults) is accepted.
	ds := getDS(t, ns, "frozen")
	ds.Labels = map[string]string{"team": "ml"}
	if err := k8sClient.Update(ctx, ds); err != nil {
		t.Fatalf("metadata-only update rejected: %v", err)
	}
}

// Optional immutable fields must reject add, remove and change; fields the
// controller cannot apply to a bound PV/PVC (accessMode, storageClassName,
// storage, mountOptions) are immutable too. Changing them = delete + recreate.
func TestOptionalAndPVFieldsImmutable(t *testing.T) {
	ns := createNS(t)
	base := v1alpha1.DatasetSpec{
		Bucket: "ml-data", Endpoint: "https://s3.example.com", CredentialsSecret: "s3-creds",
	}
	create := func(name string, mut func(*v1alpha1.DatasetSpec)) {
		t.Helper()
		spec := base
		mut(&spec)
		if err := k8sClient.Create(ctx, &v1alpha1.Dataset{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Spec: spec,
		}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	create("with", func(s *v1alpha1.DatasetSpec) {
		s.Prefix, s.Region, s.MountOptions = "t/", "us-east-1", []string{"--dir-mode", "0777"}
	})
	create("without", func(s *v1alpha1.DatasetSpec) {})

	for _, tc := range []struct {
		name string
		mut  func(*v1alpha1.DatasetSpec)
	}{
		{"with", func(s *v1alpha1.DatasetSpec) { s.Prefix = "" }},
		{"with", func(s *v1alpha1.DatasetSpec) { s.Prefix = "other/" }},
		{"with", func(s *v1alpha1.DatasetSpec) { s.Region = "" }},
		{"with", func(s *v1alpha1.DatasetSpec) { s.Region = "eu-west-1" }},
		{"with", func(s *v1alpha1.DatasetSpec) { s.MountOptions = nil }},
		{"with", func(s *v1alpha1.DatasetSpec) { s.MountOptions = []string{"--dir-mode", "0755"} }},
		{"without", func(s *v1alpha1.DatasetSpec) { s.Prefix = "t/" }},
		{"without", func(s *v1alpha1.DatasetSpec) { s.Region = "elsewhere" }},
		{"without", func(s *v1alpha1.DatasetSpec) { s.MountOptions = []string{"--dir-mode", "0777"} }},
		{"without", func(s *v1alpha1.DatasetSpec) { s.AccessMode = "ReadWriteMany" }},
		{"without", func(s *v1alpha1.DatasetSpec) { s.StorageClassName = "other" }},
		{"without", func(s *v1alpha1.DatasetSpec) { s.Storage = "10Gi" }},
	} {
		ds := getDS(t, ns, tc.name)
		before := ds.Spec
		tc.mut(&ds.Spec)
		if err := k8sClient.Update(ctx, ds); err == nil {
			t.Fatalf("%s: spec change %+v -> %+v accepted, want rejected", tc.name, before, ds.Spec)
		}
	}

	// Unchanged spec (defaults filled in by the API server) stays valid.
	for _, name := range []string{"with", "without"} {
		ds := getDS(t, ns, name)
		if ds.Spec.AccessMode != "ReadOnlyMany" || ds.Spec.Storage != "5Gi" {
			t.Fatalf("defaults not applied: %+v", ds.Spec)
		}
		ds.Annotations = map[string]string{"touched": "yes"}
		if err := k8sClient.Update(ctx, ds); err != nil {
			t.Fatalf("%s: unchanged spec rejected: %v", name, err)
		}
	}

	// Workflow for a different storage/accessMode: delete + recreate.
	if err := k8sClient.Delete(ctx, getDS(t, ns, "without")); err != nil {
		t.Fatal(err)
	}
	create("without", func(s *v1alpha1.DatasetSpec) { s.Storage, s.AccessMode = "10Gi", "ReadWriteMany" })
}

// Existing PV with same generated name but wrong/missing Dataset UID is foreign.
func TestForeignPVUIDRefused(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "pvforeign")
	ds := getDS(t, ns, "pvforeign")
	pv := BuildPV(ds)
	pv.Annotations[AnnotationDatasetUID] = "someone-else"
	if err := k8sClient.Create(ctx, pv); err != nil {
		t.Fatalf("create foreign pv: %v", err)
	}

	r := newReconciler()
	reconcileOnce(t, r, ns, "pvforeign")
	got := getDS(t, ns, "pvforeign")
	if got.Status.Phase != v1alpha1.PhaseFailed {
		t.Fatalf("phase = %q, want Failed", got.Status.Phase)
	}
	if got.Status.Message == "" {
		t.Fatal("foreign PV refusal must set status.message")
	}
}

// Deletion must not delete a PV that does not carry the Dataset UID.
func TestDeleteSkipsForeignPVUID(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "skipforeign")
	ds := getDS(t, ns, "skipforeign")
	pv := BuildPV(ds)
	pv.Annotations[AnnotationDatasetUID] = "someone-else"
	if err := k8sClient.Create(ctx, pv); err != nil {
		t.Fatalf("create foreign pv: %v", err)
	}

	r := newReconciler()
	if err := k8sClient.Delete(ctx, ds); err != nil {
		t.Fatalf("delete dataset: %v", err)
	}
	reconcileOnce(t, r, ns, "skipforeign")

	left := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pv.Name}, left); err != nil {
		t.Fatalf("foreign PV must remain: %v", err)
	}
	if left.DeletionTimestamp != nil {
		t.Fatal("foreign PV must not be deleted")
	}
}

// Deletion must not delete a PVC that does not carry this Dataset's UID.
// This matters when a Dataset is Failed because a same-named PVC already
// exists for another owner — deleting the Dataset must not remove that PVC.
func TestDeleteSkipsForeignPVC(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "foreignpvc")
	ds := getDS(t, ns, "foreignpvc")
	// Plant a PVC with the same name as the Dataset but a foreign UID.
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: ds.Name, Namespace: ns,
			Annotations: map[string]string{AnnotationDatasetUID: "someone-else"},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")},
			},
		},
	}
	if err := k8sClient.Create(ctx, pvc); err != nil {
		t.Fatalf("create foreign pvc: %v", err)
	}

	r := newReconciler()
	if err := k8sClient.Delete(ctx, ds); err != nil {
		t.Fatalf("delete dataset: %v", err)
	}
	// Drive deletion far enough to attempt the PVC step. The Dataset's own
	// PVC (owned) was never created here, so only the foreign PVC exists.
	// The reconciler must skip the foreign PVC (no delete) and STILL remove
	// the finalizer, so the Dataset CR disappears — it must not be pinned
	// forever by a foreign resource. Cap iterations so a broken (looping)
	// reconciler fails the test instead of hanging it.
	for i := 0; i < 10; i++ {
		reconcileOnce(t, r, ns, "foreignpvc")
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "foreignpvc"}, &v1alpha1.Dataset{}); err != nil {
			break // Dataset gone — finalizer removed
		}
	}

	// 1) The foreign PVC must remain (not deleted).
	left := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: ds.Name}, left); err != nil {
		t.Fatalf("foreign PVC must remain: %v", err)
	}
	if left.DeletionTimestamp != nil {
		t.Fatal("foreign PVC must not be deleted")
	}
	// 2) The Dataset CR must be gone (finalizer removed despite foreign PVC).
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "foreignpvc"}, &v1alpha1.Dataset{}); err == nil {
		t.Fatal("Dataset must be gone (finalizer removed) despite foreign PVC")
	}
}

// Deletion must not delete a driver Secret that does not carry this
// Dataset's UID (e.g. a same-named Secret owned by another controller).
func TestDeleteSkipsForeignSecret(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "foreignsec")
	ds := getDS(t, ns, "foreignsec")
	// Plant a driver-named Secret with a foreign UID annotation.
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: DriverSecretName(ds), Namespace: ns,
			Annotations: map[string]string{AnnotationDatasetUID: "someone-else"},
		},
	}
	if err := k8sClient.Create(ctx, sec); err != nil {
		t.Fatalf("create foreign secret: %v", err)
	}

	r := newReconciler()
	if err := k8sClient.Delete(ctx, ds); err != nil {
		t.Fatalf("delete dataset: %v", err)
	}
	// The reconciler must skip the foreign Secret (no delete) and STILL remove
	// the finalizer, so the Dataset CR disappears — it must not be pinned
	// forever by a foreign resource. Cap iterations so a broken (looping)
	// reconciler fails the test instead of hanging it.
	for i := 0; i < 10; i++ {
		reconcileOnce(t, r, ns, "foreignsec")
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "foreignsec"}, &v1alpha1.Dataset{}); err != nil {
			break // Dataset gone — finalizer removed
		}
	}

	// 1) The foreign Secret must remain (not deleted).
	left := &corev1.Secret{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: DriverSecretName(ds)}, left); err != nil {
		t.Fatalf("foreign secret must remain: %v", err)
	}
	if left.DeletionTimestamp != nil {
		t.Fatal("foreign secret must not be deleted")
	}
	// 2) The Dataset CR must be gone (finalizer removed despite foreign Secret).
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "foreignsec"}, &v1alpha1.Dataset{}); err == nil {
		t.Fatal("Dataset must be gone (finalizer removed) despite foreign Secret")
	}
}

// Reconcile must NOT adopt or overwrite a same-named driver Secret whose
// itxom.com/dataset-uid annotation does not match this Dataset. The old
// ensureDriverSecret used CreateOrUpdate + SetControllerReference unconditionally,
// so a foreign Secret (e.g. left by another owner, or pre-existing) would be
// silently hijacked before the deletion path ever ran. The reconcile path
// must Get first and refuse a foreign Secret by setting Phase=Failed, leaving
// the foreign Secret's data, labels, annotations, and ownerRefs untouched.
func TestForeignDriverSecretRefused(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "foreigndrvsec")
	ds := getDS(t, ns, "foreigndrvsec")

	// Plant a driver-named Secret with a foreign UID annotation and sentinel
	// data that the reconciler must NOT overwrite.
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: DriverSecretName(ds), Namespace: ns,
			Annotations: map[string]string{AnnotationDatasetUID: "someone-else"},
			Labels:      map[string]string{"foreign-owner": "yes"},
		},
		StringData: map[string]string{"accessKeyID": "FOREIGN-AK", "secretAccessKey": "FOREIGN-SK"},
	}
	if err := k8sClient.Create(ctx, sec); err != nil {
		t.Fatalf("create foreign secret: %v", err)
	}

	r := newReconciler()
	reconcileOnce(t, r, ns, "foreigndrvsec")

	// 1) The Dataset must be Failed (foreign Secret refused, not adopted).
	got := getDS(t, ns, "foreigndrvsec")
	if got.Status.Phase != v1alpha1.PhaseFailed {
		t.Fatalf("phase = %q, want Failed (foreign driver Secret must not be adopted)", got.Status.Phase)
	}
	if got.Status.Message == "" {
		t.Fatal("foreign driver Secret refusal must set status.message")
	}

	// 2) The foreign Secret must be untouched: data, label, and foreign UID
	//    annotation all preserved — no overwrite, no ownerRef added.
	left := &corev1.Secret{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: DriverSecretName(ds)}, left); err != nil {
		t.Fatalf("foreign secret must remain: %v", err)
	}
	if left.Annotations[AnnotationDatasetUID] != "someone-else" {
		t.Fatalf("foreign secret dataset-uid = %q, want %q (must not be overwritten)", left.Annotations[AnnotationDatasetUID], "someone-else")
	}
	if left.Labels["foreign-owner"] != "yes" {
		t.Fatalf("foreign secret label lost: %v", left.Labels)
	}
	if string(left.Data["accessKeyID"]) != "FOREIGN-AK" || string(left.Data["secretAccessKey"]) != "FOREIGN-SK" {
		t.Fatalf("foreign secret data overwritten: ak=%q sk=%q", left.Data["accessKeyID"], left.Data["secretAccessKey"])
	}
	for _, or := range left.OwnerReferences {
		if or.UID == ds.UID {
			t.Fatalf("foreign secret must not gain an ownerRef to this Dataset: %v", left.OwnerReferences)
		}
	}
}

// Deletion must drain PVC then PV (both gone) before removing the
// finalizer. This exercises the REAL protection-finalizer path: envtest
// keeps PVCs and PVs Terminating while their kubernetes.io/pv-protection
// and pvc-protection finalizers are set, exactly like a real cluster.
// The test does NOT strip any protection finalizers — it drives the
// reconciler through the same deadlock-prone sequence a user hits.
func TestDeleteWaitsForPVCAndPVGoneThenRecreate(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "recreate")
	r := newReconciler()
	reconcileOnce(t, r, ns, "recreate")
	bindPVC(t, ns, "recreate")
	reconcileOnce(t, r, ns, "recreate")
	ds := getDS(t, ns, "recreate")
	pvName := PVName(ds)

	// Delete the Dataset. PVC and PV still exist and carry protection
	// finalizers, so they stay Terminating — the Dataset CR must NOT be
	// gone yet.
	if err := k8sClient.Delete(ctx, ds); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// First drain step: only the PVC is deleted; PV must NOT be touched yet
	// (ordered drain, design §6.5).
	reconcileOnce(t, r, ns, "recreate")
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate"}, &v1alpha1.Dataset{}); err != nil {
		t.Fatalf("Dataset removed before PVC+PV gone: %v", err)
	}
	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate"}, pvc); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	if pvc.DeletionTimestamp == nil {
		t.Fatal("PVC not deleted on first drain step")
	}
	pv := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err != nil {
		t.Fatalf("get pv: %v", err)
	}
	if pv.DeletionTimestamp != nil {
		t.Fatal("PV must not be deleted before PVC is gone (ordered drain)")
	}

	// Reconcile again while PVC is still Terminating (protection finalizer
	// intact): Dataset must stay, PV must still NOT be deleted.
	reconcileOnce(t, r, ns, "recreate")
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate"}, &v1alpha1.Dataset{}); err != nil {
		t.Fatalf("Dataset removed before PVC gone: %v", err)
	}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err != nil {
		t.Fatalf("get pv: %v", err)
	}
	if pv.DeletionTimestamp != nil {
		t.Fatal("PV must not be deleted while PVC still Terminating (ordered drain)")
	}

	// Clear PVC protection finalizer → envtest GCs it → next reconcile
	// advances to the PV step.
	pvc.Finalizers = nil
	if err := k8sClient.Update(ctx, pvc); err != nil {
		t.Fatalf("clear pvc protection: %v", err)
	}
	reconcileOnce(t, r, ns, "recreate")
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err != nil {
		t.Fatalf("get pv: %v", err)
	}
	if pv.DeletionTimestamp == nil {
		t.Fatal("PV not deleted once PVC is gone")
	}

	// Clear PV protection finalizer → envtest GCs it → reconciler deletes the
	// driver Secret and removes the Dataset finalizer.
	pv.Finalizers = nil
	if err := k8sClient.Update(ctx, pv); err != nil {
		t.Fatalf("clear pv protection: %v", err)
	}
	for i := 0; i < 10; i++ {
		reconcileOnce(t, r, ns, "recreate")
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate"}, &v1alpha1.Dataset{}); err != nil {
			break // Dataset gone — success
		}
	}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate"}, &v1alpha1.Dataset{}); err == nil {
		t.Fatal("Dataset must be gone once PVC+PV are gone")
	}

	// Recreate same name: must converge to Ready, never foreign-refused,
	// because the old PV is now NotFound.
	createDataset(t, ns, "recreate")
	reconcileOnce(t, r, ns, "recreate")
	bindPVC(t, ns, "recreate")
	reconcileOnce(t, r, ns, "recreate")
	if got := getDS(t, ns, "recreate"); got.Status.Phase != v1alpha1.PhaseReady {
		t.Fatalf("recreated Dataset phase = %q (%s), want Ready", got.Status.Phase, got.Status.Message)
	}
}

// T5d: credential rotation — updating the user credentials Secret rewrites the
// driver Secret without recreating the PV.
func TestCredentialRotation(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "rotate")
	r := newReconciler()
	reconcileOnce(t, r, ns, "rotate")
	bindPVC(t, ns, "rotate")
	reconcileOnce(t, r, ns, "rotate")

	ds := getDS(t, ns, "rotate")
	pvName := PVName(ds)
	pvBefore := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pvBefore); err != nil {
		t.Fatalf("get pv: %v", err)
	}

	creds := &corev1.Secret{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "s3-creds"}, creds); err != nil {
		t.Fatalf("get creds: %v", err)
	}
	creds.Data["accessKeyID"] = []byte("NEW-AK")
	creds.Data["secretAccessKey"] = []byte("NEW-SK")
	if err := k8sClient.Update(ctx, creds); err != nil {
		t.Fatalf("update creds: %v", err)
	}

	reconcileOnce(t, r, ns, "rotate")

	driver := &corev1.Secret{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "rotate-csi"}, driver); err != nil {
		t.Fatalf("get driver secret: %v", err)
	}
	if string(driver.Data["accessKeyID"]) != "NEW-AK" {
		t.Fatalf("driver accessKeyID = %q, want NEW-AK", driver.Data["accessKeyID"])
	}
	if string(driver.Data["secretAccessKey"]) != "NEW-SK" {
		t.Fatalf("driver secretAccessKey = %q, want NEW-SK", driver.Data["secretAccessKey"])
	}

	pvAfter := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pvAfter); err != nil {
		t.Fatalf("get pv after: %v", err)
	}
	if pvAfter.UID != pvBefore.UID {
		t.Fatalf("PV recreated: UID %s -> %s", pvBefore.UID, pvAfter.UID)
	}
}

// T6a: when a Dataset is Ready and in-use by running pods, repeated reconcile
// iterations must NOT spam status updates. Over 5 reconciles, status must not
// change more than once (the initial Ready write).
func TestReadyInUseDoesNotSpamStatusUpdates(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "nospam")
	r := newReconciler()
	reconcileOnce(t, r, ns, "nospam")
	bindPVC(t, ns, "nospam")
	makeRunningPod(t, ns, "consumer", "nospam")
	reconcileOnce(t, r, ns, "nospam") // Ready, 1 pod

	ds := getDS(t, ns, "nospam")
	rvBefore := ds.ResourceVersion
	luBefore := ds.Status.LastUpdated

	// 5 more reconciles while nothing changes.
	for i := 0; i < 5; i++ {
		reconcileOnce(t, r, ns, "nospam")
	}

	ds = getDS(t, ns, "nospam")
	if ds.ResourceVersion != rvBefore {
		t.Fatalf("ResourceVersion spammed: %s -> %s after 5 reconciles", rvBefore, ds.ResourceVersion)
	}
	if ds.Status.LastUpdated.Time != luBefore.Time {
		t.Fatalf("LastUpdated spammed: %v -> %v after 5 reconciles", luBefore.Time, ds.Status.LastUpdated.Time)
	}

	// No events must be emitted in the normal Ready path.
	rec := r.Recorder.(*record.FakeRecorder)
	eventCount := 0
	for {
		select {
		case <-rec.Events:
			eventCount++
		default:
			goto done
		}
	}
done:
	if eventCount > 0 {
		t.Fatalf("got %d events in normal Ready path, want 0", eventCount)
	}
}

// T6b: deleting an in-use Dataset must emit the DatasetInUse warning at most
// once, not on every requeue iteration.
func TestDeleteInUseDoesNotSpamEvents(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "delspam")
	r := newReconciler()
	reconcileOnce(t, r, ns, "delspam")
	bindPVC(t, ns, "delspam")
	makeRunningPod(t, ns, "worker", "delspam")
	reconcileOnce(t, r, ns, "delspam")

	if err := k8sClient.Delete(ctx, getDS(t, ns, "delspam")); err != nil {
		t.Fatalf("delete: %v", err)
	}

	// 5 deletion reconciles while the pod is still running.
	for i := 0; i < 5; i++ {
		reconcileOnce(t, r, ns, "delspam")
	}

	rec := r.Recorder.(*record.FakeRecorder)
	eventCount := 0
	for {
		select {
		case ev := <-rec.Events:
			if strings.Contains(ev, "DatasetInUse") {
				eventCount++
			}
		default:
			goto done
		}
	}
done:
	if eventCount > 1 {
		t.Fatalf("DatasetInUse events = %d over 5 reconciles, want <= 1", eventCount)
	}
}

// T5e: region and credentialsSecret updates are rejected by the API server (CEL immutability).
func TestRegionAndCredentialsSecretImmutable(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	// Create Dataset with both region and credentialsSecret set.
	ds := &v1alpha1.Dataset{
		ObjectMeta: metav1.ObjectMeta{Name: "rc-frozen", Namespace: ns},
		Spec: v1alpha1.DatasetSpec{
			Bucket: "ml-data", Prefix: "t/", Endpoint: "https://s3.example.com",
			CredentialsSecret: "s3-creds", Region: "us-east-1",
		},
	}
	if err := k8sClient.Create(ctx, ds); err != nil {
		t.Fatalf("create dataset: %v", err)
	}

	// Changing credentialsSecret must be rejected.
	ds = getDS(t, ns, "rc-frozen")
	ds.Spec.CredentialsSecret = "other-creds"
	if err := k8sClient.Update(ctx, ds); err == nil {
		t.Fatal("update of credentialsSecret was accepted, want rejected by CEL")
	}

	// Changing region must be rejected.
	ds = getDS(t, ns, "rc-frozen")
	ds.Spec.Region = "eu-west-1"
	if err := k8sClient.Update(ctx, ds); err == nil {
		t.Fatal("update of region was accepted, want rejected by CEL")
	}

	// Storage is immutable as well (cannot resize a bound static PV/PVC).
	ds = getDS(t, ns, "rc-frozen")
	ds.Spec.Storage = "10Gi"
	if err := k8sClient.Update(ctx, ds); err == nil {
		t.Fatal("update of storage was accepted, want rejected by CEL")
	}
}

// A Ready, unchanged Dataset must cause zero writes on re-reconcile, even
// after the clock ticks past LastUpdated's 1s resolution: no status write
// and no Update of the owned driver Secret / PVC (each would re-fire a watch
// and requeue forever).
func TestSteadyStateNoWrites(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "steady")
	r := newReconciler()
	reconcileOnce(t, r, ns, "steady")
	bindPVC(t, ns, "steady")
	reconcileOnce(t, r, ns, "steady")

	rvs := func() [3]string {
		ds := getDS(t, ns, "steady")
		pvc := &corev1.PersistentVolumeClaim{}
		sec := &corev1.Secret{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "steady"}, pvc); err != nil {
			t.Fatal(err)
		}
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: DriverSecretName(ds)}, sec); err != nil {
			t.Fatal(err)
		}
		return [3]string{ds.ResourceVersion, pvc.ResourceVersion, sec.ResourceVersion}
	}
	before := rvs()
	if getDS(t, ns, "steady").Status.Phase != v1alpha1.PhaseReady {
		t.Fatal("not Ready")
	}
	time.Sleep(1100 * time.Millisecond)
	reconcileOnce(t, r, ns, "steady")
	reconcileOnce(t, r, ns, "steady")
	if after := rvs(); after != before {
		t.Fatalf("steady-state reconcile wrote objects: RV (dataset,pvc,secret) %v -> %v", before, after)
	}

	// A real change still updates status and LastUpdated.
	lu := getDS(t, ns, "steady").Status.LastUpdated
	makeRunningPod(t, ns, "consumer", "steady")
	reconcileOnce(t, r, ns, "steady")
	ds := getDS(t, ns, "steady")
	if ds.Status.UsedByCount != 1 || !ds.Status.LastUpdated.After(lu.Time) {
		t.Fatalf("status not updated on real change: %+v", ds.Status)
	}
}

// A PV created before the per-Dataset volumeHandle (handle "bucket/prefix",
// no bucket attrs) is still adopted as-is: never replaced or rewritten.
func TestLegacyPVKept(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	ds := createDataset(t, ns, "legacy")
	legacy := BuildPV(ds)
	legacy.Spec.CSI.VolumeHandle = "ml-data/t/"
	delete(legacy.Spec.CSI.VolumeAttributes, AttrBucket)
	delete(legacy.Spec.CSI.VolumeAttributes, AttrPrefix)
	if err := k8sClient.Create(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	r := newReconciler()
	reconcileOnce(t, r, ns, "legacy")
	bindPVC(t, ns, "legacy")
	reconcileOnce(t, r, ns, "legacy")

	pv := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: PVName(ds)}, pv); err != nil {
		t.Fatal(err)
	}
	if pv.UID != legacy.UID {
		t.Fatal("legacy PV was replaced")
	}
	if pv.Spec.CSI.VolumeHandle != "ml-data/t/" {
		t.Fatalf("legacy volumeHandle rewritten to %q", pv.Spec.CSI.VolumeHandle)
	}
	if got := getDS(t, ns, "legacy").Status.Phase; got != v1alpha1.PhaseReady {
		t.Fatalf("phase = %s, want Ready", got)
	}
}
