package controller

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

func testDataset() *v1alpha1.Dataset {
	return &v1alpha1.Dataset{
		ObjectMeta: metav1.ObjectMeta{Name: "train", Namespace: "ml", UID: types.UID("dataset-uid-1")},
		Spec: v1alpha1.DatasetSpec{
			Bucket: "ml-data", Prefix: "t/2024/", Endpoint: "https://s3.example.com",
			Region: "us-east-1", CredentialsSecret: "s3-creds",
			AccessMode: "ReadWriteMany", StorageClassName: "k8s-csi-s3",
			Storage: "5Gi", MountOptions: []string{"--dir-mode", "0777"},
		},
	}
}

func TestNames(t *testing.T) {
	d := testDataset()
	if got := PVName(d); !strings.HasPrefix(got, "itxom-ml-train-") {
		t.Fatalf("PVName = %q, want itxom-ml-train-<hash>", got)
	}
	if len(PVName(d)) > 63 {
		t.Fatalf("PVName length = %d, want <= 63", len(PVName(d)))
	}
	if got := DriverSecretName(d); got != "train-csi" {
		t.Fatalf("DriverSecretName = %q, want train-csi", got)
	}
}

func TestPVNameAvoidsNamespaceNameCollision(t *testing.T) {
	a := testDataset()
	a.Namespace, a.Name = "a-b", "c"
	b := testDataset()
	b.Namespace, b.Name = "a", "b-c"
	if PVName(a) == PVName(b) {
		t.Fatalf("PVName collision: %q", PVName(a))
	}
}

func TestPVNameTruncatesToDNSLabel(t *testing.T) {
	d := testDataset()
	d.Namespace = "namespace-with-a-very-very-long-name"
	d.Name = "dataset-with-a-very-very-long-name-that-would-overflow-a-pv-name"
	got := PVName(d)
	if len(got) > 63 {
		t.Fatalf("PVName = %q length %d, want <= 63", got, len(got))
	}
	if strings.HasSuffix(got, "-") {
		t.Fatalf("PVName must not end with hyphen: %q", got)
	}
}

func TestBuildDriverSecret(t *testing.T) {
	creds := &corev1.Secret{Data: map[string][]byte{
		"accessKeyID": []byte("AK"), "secretAccessKey": []byte("SK"),
	}}
	s := BuildDriverSecret(testDataset(), creds)
	if s.Name != "train-csi" || s.Namespace != "ml" {
		t.Fatalf("bad name/ns: %s/%s", s.Namespace, s.Name)
	}
	if s.Annotations[AnnotationDatasetUID] != "dataset-uid-1" {
		t.Fatalf("driver secret UID annotation = %q", s.Annotations[AnnotationDatasetUID])
	}
	want := map[string]string{
		"accessKeyID": "AK", "secretAccessKey": "SK",
		"endpoint": "https://s3.example.com", "region": "us-east-1",
	}
	for k, v := range want {
		if s.StringData[k] != v {
			t.Fatalf("StringData[%s] = %q, want %q", k, s.StringData[k], v)
		}
	}
}

func TestBuildPV(t *testing.T) {
	d := testDataset()
	pv := BuildPV(d)
	if pv.Name != PVName(d) {
		t.Fatalf("PV name = %q, want %q", pv.Name, PVName(d))
	}
	if pv.Annotations[AnnotationDatasetUID] != string(d.UID) {
		t.Fatalf("dataset UID annotation = %q", pv.Annotations[AnnotationDatasetUID])
	}
	if pv.Annotations[AnnotationPVNameInput] != "ml/train" {
		t.Fatalf("pv name input annotation = %q", pv.Annotations[AnnotationPVNameInput])
	}
	if pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimRetain {
		t.Fatal("PV reclaim policy must be Retain")
	}
	csi := pv.Spec.CSI
	if csi.Driver != "ru.yandex.s3.csi" || csi.VolumeHandle != "itxom-dataset-uid-1" {
		t.Fatalf("csi = %+v", csi)
	}
	if csi.VolumeAttributes["capacity"] != "5Gi" {
		t.Fatalf("capacity attr = %q", csi.VolumeAttributes["capacity"])
	}
	if csi.VolumeAttributes[AttrBucket] != "ml-data" || csi.VolumeAttributes[AttrPrefix] != "t/2024/" {
		t.Fatalf("bucket/prefix attrs = %v", csi.VolumeAttributes)
	}
	// Upstream "bucket" key would make the provisioner semantics leak in.
	if _, ok := csi.VolumeAttributes["bucket"]; ok {
		t.Fatalf("bucket must not be an upstream volumeAttribute: %v", csi.VolumeAttributes)
	}
	if csi.ReadOnly {
		t.Fatal("ReadWriteMany PV must not be CSI readOnly")
	}
	if csi.VolumeAttributes["mounter"] != "geesefs" || csi.VolumeAttributes["options"] != "--memory-limit 1000 --dir-mode 0777" {
		t.Fatalf("volumeAttributes = %v", csi.VolumeAttributes)
	}
	for _, ref := range []*corev1.SecretReference{
		csi.ControllerPublishSecretRef, csi.NodeStageSecretRef, csi.NodePublishSecretRef,
	} {
		if ref == nil || ref.Name != "train-csi" || ref.Namespace != "ml" {
			t.Fatalf("secret ref = %+v", ref)
		}
	}
	if pv.Spec.ClaimRef.Name != "train" || pv.Spec.ClaimRef.Namespace != "ml" {
		t.Fatalf("claimRef = %+v", pv.Spec.ClaimRef)
	}
	if pv.Spec.AccessModes[0] != corev1.ReadWriteMany {
		t.Fatalf("accessModes = %v", pv.Spec.AccessModes)
	}
	if pv.Labels[LabelName] != "train" || pv.Labels[LabelNamespace] != "ml" {
		t.Fatalf("labels = %v", pv.Labels)
	}
}

func TestBuildPVC(t *testing.T) {
	d := testDataset()
	pvc := BuildPVC(d)
	if pvc.Name != "train" || pvc.Namespace != "ml" {
		t.Fatalf("pvc = %s/%s", pvc.Namespace, pvc.Name)
	}
	if pvc.Spec.VolumeName != PVName(d) {
		t.Fatalf("volumeName = %q, want %q", pvc.Spec.VolumeName, PVName(d))
	}
	if pvc.Annotations[AnnotationDatasetUID] != "dataset-uid-1" {
		t.Fatalf("pvc UID annotation = %q", pvc.Annotations[AnnotationDatasetUID])
	}
	if *pvc.Spec.StorageClassName != "k8s-csi-s3" {
		t.Fatalf("storageClassName = %v", pvc.Spec.StorageClassName)
	}
	if got := pvc.Spec.Resources.Requests.Storage().String(); got != "5Gi" {
		t.Fatalf("storage request = %s", got)
	}
}

// Two Datasets pointing at the same bucket/prefix (other namespace, endpoint
// or creds) must get distinct volume handles: the node plugin keys staging
// and the GeeseFS systemd unit on it.
func TestVolumeHandleUniquePerDataset(t *testing.T) {
	a := testDataset()
	b := testDataset()
	b.Namespace, b.UID, b.Spec.Endpoint = "other", "dataset-uid-2", "https://other.example.com"
	ha, hb := BuildPV(a).Spec.CSI.VolumeHandle, BuildPV(b).Spec.CSI.VolumeHandle
	if ha == hb {
		t.Fatalf("volume handles collide: %q", ha)
	}
	for _, d := range []*v1alpha1.Dataset{a, b} {
		attrs := BuildPV(d).Spec.CSI.VolumeAttributes
		if attrs[AttrBucket] != "ml-data" || attrs[AttrPrefix] != "t/2024/" {
			t.Fatalf("bucket/prefix attrs = %v", attrs)
		}
	}
}

func TestVolumeHandleNoPrefix(t *testing.T) {
	d := testDataset()
	d.Spec.Prefix = ""
	attrs := BuildPV(d).Spec.CSI.VolumeAttributes
	if p, ok := attrs[AttrPrefix]; !ok || p != "" || attrs[AttrBucket] != "ml-data" {
		t.Fatalf("no-prefix attrs = %v", attrs)
	}
}

func TestPVReadOnlyForReadOnlyMany(t *testing.T) {
	d := testDataset()
	d.Spec.AccessMode = "ReadOnlyMany"
	if !BuildPV(d).Spec.CSI.ReadOnly {
		t.Fatal("ReadOnlyMany PV must set CSI readOnly=true")
	}
}
