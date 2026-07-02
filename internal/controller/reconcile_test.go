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
func TestRecreateSameNameWaitsForTerminatingPVC(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "re")
	r := newReconciler()
	reconcileOnce(t, r, ns, "re")

	// Simulate old-generation teardown: delete PVC directly (owner GC absent in envtest).
	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "re"}, pvc); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	if err := k8sClient.Delete(ctx, pvc); err != nil {
		t.Fatalf("delete pvc: %v", err)
	}
	// Delete the Dataset; deletion reconcile removes our finalizer (Task 8).
	// Until Task 8 lands, strip it manually so the CR disappears.
	ds := getDS(t, ns, "re")
	if err := k8sClient.Delete(ctx, ds); err != nil {
		t.Fatalf("delete ds: %v", err)
	}
	reconcileOnce(t, r, ns, "re")
	leftover := &v1alpha1.Dataset{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "re"}, leftover); err == nil {
		leftover.Finalizers = nil
		_ = k8sClient.Update(ctx, leftover)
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

// T3: delete not-in-use Dataset → PV deleted, finalizer removed, CR gone.
func TestDeleteNotInUse(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "gone")
	r := newReconciler()
	reconcileOnce(t, r, ns, "gone")

	if err := k8sClient.Delete(ctx, getDS(t, ns, "gone")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	reconcileOnce(t, r, ns, "gone")

	// CR disappears once finalizer is removed.
	err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "gone"}, &v1alpha1.Dataset{})
	if err == nil {
		t.Fatal("dataset still exists after deletion reconcile")
	}
	// PV has deletionTimestamp (pv-protection finalizer keeps it Terminating in envtest).
	pv := &corev1.PersistentVolume{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: ns + "-gone"}, pv); err == nil {
		if pv.DeletionTimestamp == nil {
			t.Fatal("PV not deleted")
		}
	}
}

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

// T4: bucket/prefix/endpoint updates are rejected by the API server (CEL).
func TestImmutableFieldsRejected(t *testing.T) {
	ns := createNS(t)
	createCreds(t, ns)
	createDataset(t, ns, "frozen")

	for field, mutate := range map[string]func(*v1alpha1.Dataset){
		"bucket":   func(d *v1alpha1.Dataset) { d.Spec.Bucket = "other-bucket" },
		"prefix":   func(d *v1alpha1.Dataset) { d.Spec.Prefix = "other/" },
		"endpoint": func(d *v1alpha1.Dataset) { d.Spec.Endpoint = "https://other.example.com" },
	} {
		ds := getDS(t, ns, "frozen")
		mutate(ds)
		if err := k8sClient.Update(ctx, ds); err == nil {
			t.Fatalf("update of immutable field %q was accepted", field)
		}
	}
	// Mutable field still updates fine.
	ds := getDS(t, ns, "frozen")
	ds.Spec.Region = "eu-west-1"
	if err := k8sClient.Update(ctx, ds); err != nil {
		t.Fatalf("mutable region update rejected: %v", err)
	}
}
