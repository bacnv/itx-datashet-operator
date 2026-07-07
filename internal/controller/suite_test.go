package controller

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

var (
	k8sClient client.Client
	scheme    = runtime.NewScheme()
	ctx       = context.Background()
	nsCounter int
)

func TestMain(m *testing.M) {
	testEnv := &envtest.Environment{
		CRDDirectoryPaths: []string{filepath.Join("..", "..", "config", "crd", "bases")},
	}
	cfg, err := testEnv.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "envtest start: %v\n", err)
		os.Exit(1)
	}
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintf(os.Stderr, "client: %v\n", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = testEnv.Stop()
	os.Exit(code)
}

func newReconciler() *DatasetReconciler {
	return &DatasetReconciler{
		Client: k8sClient, Scheme: scheme, Recorder: record.NewFakeRecorder(50),
	}
}

func createNS(t *testing.T) string {
	t.Helper()
	nsCounter++
	name := fmt.Sprintf("test-%d-%d", os.Getpid(), nsCounter)
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := k8sClient.Create(ctx, ns); err != nil {
		t.Fatalf("create ns: %v", err)
	}
	return name
}

func createCreds(t *testing.T, ns string) {
	t.Helper()
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "s3-creds", Namespace: ns},
		Data: map[string][]byte{
			"accessKeyID": []byte("AK"), "secretAccessKey": []byte("SK"),
		},
	}
	if err := k8sClient.Create(ctx, s); err != nil {
		t.Fatalf("create creds: %v", err)
	}
}

func createDataset(t *testing.T, ns, name string) *v1alpha1.Dataset {
	t.Helper()
	d := &v1alpha1.Dataset{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: v1alpha1.DatasetSpec{
			Bucket: "ml-data", Prefix: "t/", Endpoint: "https://s3.example.com",
			CredentialsSecret: "s3-creds",
		},
	}
	if err := k8sClient.Create(ctx, d); err != nil {
		t.Fatalf("create dataset: %v", err)
	}
	return d
}

func reconcileOnce(t *testing.T, r *DatasetReconciler, ns, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(ctx, ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: ns, Name: name},
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return res
}

func getDS(t *testing.T, ns, name string) *v1alpha1.Dataset {
	t.Helper()
	d := &v1alpha1.Dataset{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, d); err != nil {
		t.Fatalf("get dataset: %v", err)
	}
	return d
}

// bindPVC simulates the PV controller (absent in envtest) marking the PVC Bound.
func bindPVC(t *testing.T, ns, name string) {
	t.Helper()
	pvc := &corev1.PersistentVolumeClaim{}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, pvc); err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	pvc.Status.Phase = corev1.ClaimBound
	if err := k8sClient.Status().Update(ctx, pvc); err != nil {
		t.Fatalf("bind pvc: %v", err)
	}
}
