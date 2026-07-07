package controller

import (
	"strings"
	"testing"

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

	// Delete the Dataset; deletion reconcile deletes PVC/PV/Secret.
	ds := getDS(t, ns, "re")
	if err := k8sClient.Delete(ctx, ds); err != nil {
		t.Fatalf("delete ds: %v", err)
	}
	reconcileOnce(t, r, ns, "re")

	// Strip the Dataset finalizer so the CR disappears.
	leftover := &v1alpha1.Dataset{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "re"}, leftover); err == nil {
		leftover.Finalizers = nil
		_ = k8sClient.Update(ctx, leftover)
	}

	// We want to test that recreating a same-name Dataset waits for the terminating PVC.
	// So we keep the PVC terminating, but we clear the PV protection finalizer so the PV
	// doesn't block/requeue the reconciler before it reaches the PVC check.
	pv := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err == nil {
		pv.Finalizers = nil
		if err := k8sClient.Update(ctx, pv); err != nil {
			t.Fatalf("clear pv protection: %v", err)
		}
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
	reconcileOnce(t, r, ns, "gone")

	// PVC and PV must have deletionTimestamp (kept Terminating by finalizers in envtest).
	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "gone"}, pvc); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	if pvc.DeletionTimestamp == nil {
		t.Fatal("PVC not deleted")
	}
	pv := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err != nil {
		t.Fatalf("get pv: %v", err)
	}
	if pv.DeletionTimestamp == nil {
		t.Fatal("PV not deleted")
	}

	// Now clear the protection finalizers to let envtest garbage-collect them.
	pvc.Finalizers = nil
	if err := k8sClient.Update(ctx, pvc); err != nil {
		t.Fatalf("clear pvc protection finalizer: %v", err)
	}
	pv.Finalizers = nil
	if err := k8sClient.Update(ctx, pv); err != nil {
		t.Fatalf("clear pv protection finalizer: %v", err)
	}

	// Reconcile until the Dataset is gone (finalizer removed).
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
	// Mutable field still updates fine.
	ds := getDS(t, ns, "frozen")
	ds.Spec.Storage = "10Gi"
	if err := k8sClient.Update(ctx, ds); err != nil {
		t.Fatalf("mutable storage update rejected: %v", err)
	}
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

	// Reconcile repeatedly while PVC/PV are Terminating. The Dataset must
	// stay (finalizer not removed) and report Terminating. Cap iterations
	// so a broken reconciler cannot hang the test.
	for i := 0; i < 5; i++ {
		reconcileOnce(t, r, ns, "recreate")
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate"}, &v1alpha1.Dataset{}); err != nil {
			t.Fatalf("Dataset removed before PVC+PV gone (iteration %d): %v", i, err)
		}
		// Confirm the reconciler is actually issuing deletes (PVC and PV
		// are Terminating), not silently no-oping.
		pvc := &corev1.PersistentVolumeClaim{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate"}, pvc); err == nil && pvc.DeletionTimestamp == nil {
			t.Fatalf("PVC not deleted by reconciler (iteration %d)", i)
		}
		pv := &corev1.PersistentVolume{}
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err == nil && pv.DeletionTimestamp == nil {
			t.Fatalf("PV not deleted by reconciler (iteration %d)", i)
		}
	}

	// Now simulate the protection finalizers clearing (a real cluster does
	// this once no kubelet/controller references the PVC/PV): strip them and
	// let envtest garbage-collect. This is the ONLY finalizer manipulation
	// in the test, and it models external cluster behavior, not the operator.
	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "recreate"}, pvc); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	pvc.Finalizers = nil
	if err := k8sClient.Update(ctx, pvc); err != nil {
		t.Fatalf("clear pvc protection: %v", err)
	}
	pv := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: pvName}, pv); err != nil {
		t.Fatalf("get pv: %v", err)
	}
	pv.Finalizers = nil
	if err := k8sClient.Update(ctx, pv); err != nil {
		t.Fatalf("clear pv protection: %v", err)
	}

	// Reconcile until the Dataset is gone (finalizer removed once both PVC
	// and PV are NotFound). Cap iterations.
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

	// A mutable field (storage) still updates fine when region/credentialsSecret unchanged.
	ds = getDS(t, ns, "rc-frozen")
	ds.Spec.Storage = "10Gi"
	if err := k8sClient.Update(ctx, ds); err != nil {
		t.Fatalf("mutable storage update rejected: %v", err)
	}
}
