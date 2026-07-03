package controller

import (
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
)

func PVName(d *v1alpha1.Dataset) string           { return d.Namespace + "-" + d.Name }
func DriverSecretName(d *v1alpha1.Dataset) string { return d.Name + "-csi" }

func childLabels(d *v1alpha1.Dataset) map[string]string {
	return map[string]string{LabelName: d.Name, LabelNamespace: d.Namespace}
}

// BuildDriverSecret derives the yandex-driver-shaped Secret: credentials from
// the user secret, endpoint/region from the Dataset spec (design §6.2).
func BuildDriverSecret(d *v1alpha1.Dataset, creds *corev1.Secret) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: DriverSecretName(d), Namespace: d.Namespace, Labels: childLabels(d),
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
	handle := d.Spec.Bucket
	if d.Spec.Prefix != "" {
		handle += "/" + d.Spec.Prefix
	}
	ref := &corev1.SecretReference{Name: DriverSecretName(d), Namespace: d.Namespace}
	fs := corev1.PersistentVolumeFilesystem
	return &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: PVName(d), Labels: childLabels(d)},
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
					VolumeAttributes: map[string]string{
						"mounter": "geesefs",
						"bucket":  d.Spec.Bucket,
						"prefix":  d.Spec.Prefix,
						"options": strings.Join(d.Spec.MountOptions, " "),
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
			Name: d.Name, Namespace: d.Namespace, Labels: childLabels(d),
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
