package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	PhasePending     = "Pending"
	PhaseReady       = "Ready"
	PhaseFailed      = "Failed"
	PhaseTerminating = "Terminating"
)

// Optional fields cannot use a field-level "self == oldSelf" rule: it does not
// fire when the field is added or removed. Compare presence-normalized values
// here. accessMode/storageClassName/storage/mountOptions are immutable because
// a bound PV/PVC cannot be changed in place; delete + recreate the Dataset.
// +kubebuilder:validation:XValidation:rule="(has(self.prefix) ? self.prefix : \"\") == (has(oldSelf.prefix) ? oldSelf.prefix : \"\")",message="prefix is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.region) ? self.region : \"\") == (has(oldSelf.region) ? oldSelf.region : \"\")",message="region is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.accessMode) ? self.accessMode : \"\") == (has(oldSelf.accessMode) ? oldSelf.accessMode : \"\")",message="accessMode is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.storageClassName) ? self.storageClassName : \"\") == (has(oldSelf.storageClassName) ? oldSelf.storageClassName : \"\")",message="storageClassName is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.storage) ? self.storage : \"\") == (has(oldSelf.storage) ? oldSelf.storage : \"\")",message="storage is immutable"
// +kubebuilder:validation:XValidation:rule="(has(self.mountOptions) ? self.mountOptions : []) == (has(oldSelf.mountOptions) ? oldSelf.mountOptions : [])",message="mountOptions is immutable"
type DatasetSpec struct {
	// +kubebuilder:validation:MinLength=3
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="bucket is immutable"
	Bucket string `json:"bucket"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="endpoint is immutable"
	Endpoint string `json:"endpoint"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="credentialsSecret is immutable"
	CredentialsSecret string `json:"credentialsSecret"`
	// +optional
	Prefix string `json:"prefix,omitempty"`
	// +optional
	Region string `json:"region,omitempty"`
	// +optional
	// +kubebuilder:default=ReadOnlyMany
	// +kubebuilder:validation:Enum=ReadOnlyMany;ReadWriteMany
	AccessMode string `json:"accessMode,omitempty"`
	// +optional
	// +kubebuilder:default=k8s-csi-s3
	StorageClassName string `json:"storageClassName,omitempty"`
	// +optional
	// +kubebuilder:default="5Gi"
	Storage string `json:"storage,omitempty"`
	// +optional
	MountOptions []string `json:"mountOptions,omitempty"`
}

type DatasetStatus struct {
	// +optional
	Phase string `json:"phase,omitempty"`
	// +optional
	PVCName string `json:"pvcName,omitempty"`
	// +optional
	UsedBy []string `json:"usedBy,omitempty"`
	// +optional
	UsedByCount int `json:"usedByCount,omitempty"`
	// +optional
	Message string `json:"message,omitempty"`
	// +optional
	LastUpdated metav1.Time `json:"lastUpdated,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Used-By",type=integer,JSONPath=`.status.usedByCount`
// +kubebuilder:printcolumn:name="Bucket",type=string,JSONPath=`.spec.bucket`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type Dataset struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              DatasetSpec   `json:"spec,omitempty"`
	Status            DatasetStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type DatasetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Dataset `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Dataset{}, &DatasetList{})
}
