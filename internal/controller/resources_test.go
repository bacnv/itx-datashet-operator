package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

func testDataset() *v1alpha1.Dataset {
	return &v1alpha1.Dataset{
		ObjectMeta: metav1.ObjectMeta{Name: "train", Namespace: "ml"},
		Spec: v1alpha1.DatasetSpec{
			Bucket: "ml-data", Prefix: "t/2024/", Endpoint: "https://s3.example.com",
			Region: "us-east-1", CredentialsSecret: "s3-creds",
			AccessMode: "ReadWriteMany", StorageClassName: "k8s-csi-s3",
			Storage: "5Gi", MountOptions: []string{"--memory-limit", "1000"},
		},
	}
}

func TestNames(t *testing.T) {
	d := testDataset()
	if got := PVName(d); got != "ml-train" {
		t.Fatalf("PVName = %q, want ml-train", got)
	}
	if got := DriverSecretName(d); got != "train-csi" {
		t.Fatalf("DriverSecretName = %q, want train-csi", got)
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
	pv := BuildPV(testDataset())
	if pv.Name != "ml-train" {
		t.Fatalf("PV name = %q", pv.Name)
	}
	if pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimRetain {
		t.Fatal("PV reclaim policy must be Retain")
	}
	csi := pv.Spec.CSI
	if csi.Driver != "ru.yandex.s3.csi" || csi.VolumeHandle != "ml-data/t/2024/" {
		t.Fatalf("csi = %+v", csi)
	}
	if csi.VolumeAttributes["mounter"] != "geesefs" ||
		csi.VolumeAttributes["options"] != "--memory-limit 1000" {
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
	pvc := BuildPVC(testDataset())
	if pvc.Name != "train" || pvc.Namespace != "ml" {
		t.Fatalf("pvc = %s/%s", pvc.Namespace, pvc.Name)
	}
	if pvc.Spec.VolumeName != "ml-train" {
		t.Fatalf("volumeName = %q, want pre-bound ml-train", pvc.Spec.VolumeName)
	}
	if *pvc.Spec.StorageClassName != "k8s-csi-s3" {
		t.Fatalf("storageClassName = %v", pvc.Spec.StorageClassName)
	}
	if got := pvc.Spec.Resources.Requests.Storage().String(); got != "5Gi" {
		t.Fatalf("storage request = %s", got)
	}
}

func TestVolumeHandleNoPrefix(t *testing.T) {
	d := testDataset()
	d.Spec.Prefix = ""
	pv := BuildPV(d)
	if pv.Spec.CSI.VolumeHandle != "ml-data" {
		t.Fatalf("volumeHandle without prefix = %q, want ml-data", pv.Spec.CSI.VolumeHandle)
	}
}
