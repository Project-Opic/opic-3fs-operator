package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BatchStatus records progress inside one component.
type BatchStatus struct {
	// Index is the zero-based batch number.
	Index int32 `json:"index"`
	// Pods are the pod names covered by this batch.
	Pods []string `json:"pods,omitempty"`
	// Done is true once every pod in the batch runs the target tag and is Ready.
	Done bool `json:"done"`
	// StartedAt and CompletedAt bracket the batch.
	StartedAt   *metav1.Time `json:"startedAt,omitempty"`
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`
}

// ComponentUpgradeStatus is the per-component progress record.
type ComponentUpgradeStatus struct {
	State       string        `json:"state,omitempty"`
	FromVersion string        `json:"fromVersion,omitempty"`
	TargetTag   string        `json:"targetTag,omitempty"`
	TotalPods   int32         `json:"totalPods,omitempty"`
	UpdatedPods int32         `json:"updatedPods,omitempty"`
	Batches     []BatchStatus `json:"batches,omitempty"`
	LastError   string        `json:"lastError,omitempty"`
	CompletedAt *metav1.Time  `json:"completedAt,omitempty"`
}

// ThreeFSUpgradeSpec asks the operator to roll the cluster to a new image tag,
// one component at a time, in batches, gated by cluster health.
type ThreeFSUpgradeSpec struct {
	// ClusterRef points at the ThreeFSCluster in the same namespace.
	ClusterRef corev1.LocalObjectReference `json:"clusterRef"`

	// ImageTag is the target tag, e.g. oe-487d710. The operator rewrites pod
	// container images to <imagePrefix>/3fs-<component>:<ImageTag>; it never
	// builds or pulls images itself.
	ImageTag string `json:"imageTag"`

	// ComponentOrder is the upgrade order. Defaults to mgmtd, meta, storage, fuse.
	// +kubebuilder:validation:MaxItems=4
	ComponentOrder []string `json:"componentOrder,omitempty"`

	// BatchSize overrides the cluster upgradePolicy batch size when > 0.
	// +kubebuilder:validation:Minimum=0
	BatchSize int32 `json:"batchSize,omitempty"`

	// PauseSeconds overrides the cluster upgradePolicy pause when > 0.
	// +kubebuilder:validation:Minimum=0
	PauseSeconds int32 `json:"pauseSeconds,omitempty"`
}

const (
	UpgradePhasePending   = "Pending"
	UpgradePhaseRolling   = "Rolling"
	UpgradePhaseVerifying = "Verifying"
	UpgradePhaseSucceeded = "Succeeded"
	UpgradePhaseFailed    = "Failed"
)

// ThreeFSUpgradeStatus reports upgrade progress.
type ThreeFSUpgradeStatus struct {
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	Phase string `json:"phase,omitempty"`

	// CurrentComponent and CurrentBatch point at the in-flight work.
	CurrentComponent string `json:"currentComponent,omitempty"`
	CurrentBatch     int32  `json:"currentBatch,omitempty"`

	// CompletedComponents lists components fully rolled.
	CompletedComponents []string `json:"completedComponents,omitempty"`

	// Components holds the per-component detail.
	Components map[string]ComponentUpgradeStatus `json:"components,omitempty"`

	// NextRequeueSeconds, when set, asks the controller to re-check after the
	// given delay (batch pause).
	NextRequeueSeconds int32 `json:"nextRequeueSeconds,omitempty"`

	Conditions     []metav1.Condition `json:"conditions,omitempty"`
	StartedAt      *metav1.Time       `json:"startedAt,omitempty"`
	CompletionTime *metav1.Time       `json:"completionTime,omitempty"`
	Message        string             `json:"message,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=threefsupgrades,scope=Namespaced,shortName=tfsu
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Tag",type=string,JSONPath=`.spec.imageTag`
// +kubebuilder:printcolumn:name="Component",type=string,JSONPath=`.status.currentComponent`
// +kubebuilder:printcolumn:name="Batch",type=integer,JSONPath=`.status.currentBatch`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ThreeFSUpgrade is the Schema for the threefsupgrades API.
type ThreeFSUpgrade struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ThreeFSUpgradeSpec   `json:"spec,omitempty"`
	Status ThreeFSUpgradeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ThreeFSUpgradeList contains a list of ThreeFSUpgrade.
type ThreeFSUpgradeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ThreeFSUpgrade `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ThreeFSUpgrade{}, &ThreeFSUpgradeList{})
}

// EffectiveBatchSize resolves the batch size with the cluster default.
func (s *ThreeFSUpgradeSpec) EffectiveBatchSize(cluster ThreeFSClusterSpec) int32 {
	if s.BatchSize > 0 {
		return s.BatchSize
	}
	if cluster.UpgradePolicy.BatchSize > 0 {
		return cluster.UpgradePolicy.BatchSize
	}
	return 1
}

// EffectivePauseSeconds resolves the batch pause with the cluster default.
func (s *ThreeFSUpgradeSpec) EffectivePauseSeconds(cluster ThreeFSClusterSpec) int32 {
	if s.PauseSeconds > 0 {
		return s.PauseSeconds
	}
	if cluster.UpgradePolicy.PauseSeconds > 0 {
		return cluster.UpgradePolicy.PauseSeconds
	}
	return 30
}
