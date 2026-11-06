package controller

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/itxom/itxom-dataset-operator/api/v1alpha1"
)

const (
	Finalizer             = "itxom.com/pv-cleanup"
	ForceDeleteAnnotation = "itxom.com/force-delete"
	LabelName             = "itxom.com/name"
	LabelNamespace        = "itxom.com/namespace"
	AnnotationDatasetUID  = "itxom.com/dataset-uid"
	AnnotationPVNameInput = "itxom.com/pv-name-input"
	usedByNameCap         = 20
	csiDriverName         = "ru.yandex.s3.csi"
	// Must match third_party/k8s-csi-s3/pkg/driver (volumeBucketPrefix).
	AttrBucket = "itxom.com/bucket"
	AttrPrefix = "itxom.com/prefix"
)

var defaultGeeseFSOptions = []string{"--memory-limit", "1000"}

// PVName returns a cluster-scoped, DNS-label-safe, length-safe PV name:
// itxom-<prefix>-<hash12>. <hash12> is a stable SHA-256 prefix of
// <namespace>/<name> so namespace/name pairs that would collide under
// naive "namespace-name" concatenation cannot. <prefix> is truncated so
// the whole name stays <=63 chars and never ends in a hyphen.
func PVName(d *v1alpha1.Dataset) string {
	input := d.Namespace + "/" + d.Name
	sum := sha256.Sum256([]byte(input))
	hash := hex.EncodeToString(sum[:])[:12]
	prefix := strings.Trim(d.Namespace+"-"+d.Name, "-")
	maxPrefix := 63 - len("itxom-") - 1 - len(hash)
	if len(prefix) > maxPrefix {
		prefix = strings.TrimRight(prefix[:maxPrefix], "-")
	}
	if prefix == "" {
		return "itxom-" + hash
	}
	return "itxom-" + prefix + "-" + hash
}

func DriverSecretName(d *v1alpha1.Dataset) string { return d.Name + "-csi" }

func childLabels(d *v1alpha1.Dataset) map[string]string {
	return map[string]string{LabelName: d.Name, LabelNamespace: d.Namespace}
}

// childAnnotations stamps the owning Dataset UID on every owned child
// (PV, PVC, driver Secret) so deletion can verify ownership before delete.
func childAnnotations(d *v1alpha1.Dataset) map[string]string {
	return map[string]string{AnnotationDatasetUID: string(d.UID)}
}

func pvAnnotations(d *v1alpha1.Dataset) map[string]string {
	a := childAnnotations(d)
	a[AnnotationPVNameInput] = d.Namespace + "/" + d.Name
	return a
}

func mountOptions(d *v1alpha1.Dataset) string {
	opts := append([]string{}, defaultGeeseFSOptions...)
	opts = append(opts, d.Spec.MountOptions...)
	return strings.Join(opts, " ")
}

// BuildDriverSecret derives the yandex-driver-shaped Secret: credentials from
// the user secret, endpoint/region from the Dataset spec (design §6.2).
func BuildDriverSecret(d *v1alpha1.Dataset, creds *corev1.Secret) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: DriverSecretName(d), Namespace: d.Namespace,
			Labels: childLabels(d), Annotations: childAnnotations(d),
		},
		StringData: map[string]string{
			"accessKeyID":     string(creds.Data["accessKeyID"]),
			"secretAccessKey": string(creds.Data["secretAccessKey"]),
			"endpoint":        d.Spec.Endpoint,
			"region":          d.Spec.Region,
		},
	}
}

func BuildPV(d *v1alpha1.Dataset) *corev1.PersistentVolume {
	// VolumeHandle must be unique per Dataset: the CSI node plugin keys the
	// staging path and the GeeseFS systemd unit on it, so two Datasets with the
	// same bucket/prefix (other namespace/endpoint/creds) must not share it.
	// bucket/prefix travel as volumeAttributes; legacy PVs (handle
	// "bucket/prefix", no attributes) are left untouched and still resolve.
	handle := "itxom-" + string(d.UID)
	ref := &corev1.SecretReference{Name: DriverSecretName(d), Namespace: d.Namespace}
	fs := corev1.PersistentVolumeFilesystem
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: PVName(d), Labels: childLabels(d), Annotations: pvAnnotations(d)},
		Spec: corev1.PersistentVolumeSpec{
			StorageClassName: d.Spec.StorageClassName,
			Capacity: corev1.ResourceList{
				corev1.ResourceStorage: resource.MustParse(d.Spec.Storage),
			},
			AccessModes:                   []corev1.PersistentVolumeAccessMode{corev1.PersistentVolumeAccessMode(d.Spec.AccessMode)},
			PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimRetain,
			VolumeMode:                    &fs,
			ClaimRef: &corev1.ObjectReference{
				Namespace: d.Namespace, Name: d.Name,
			},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{
					Driver:       csiDriverName,
					VolumeHandle: handle,
					ReadOnly:     d.Spec.AccessMode == string(corev1.ReadOnlyMany),
					VolumeAttributes: map[string]string{
						"capacity": d.Spec.Storage,
						AttrBucket: d.Spec.Bucket,
						AttrPrefix: d.Spec.Prefix,
						"mounter":  "geesefs",
						"options":  mountOptions(d),
					},
					ControllerPublishSecretRef: ref,
					NodeStageSecretRef:         ref,
					NodePublishSecretRef:       ref,
				},
			},
		},
	}
}

func BuildPVC(d *v1alpha1.Dataset) *corev1.PersistentVolumeClaim {
	sc := d.Spec.StorageClassName
	fs := corev1.PersistentVolumeFilesystem
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: d.Name, Namespace: d.Namespace,
			Labels: childLabels(d), Annotations: childAnnotations(d),
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.PersistentVolumeAccessMode(d.Spec.AccessMode)},
			StorageClassName: &sc,
			VolumeName:       PVName(d),
			VolumeMode:       &fs,
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(d.Spec.Storage),
				},
			},
		},
	}
}
