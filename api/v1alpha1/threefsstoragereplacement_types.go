package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ChainTableSource points at the chain table CSV that must be uploaded before
// the new node becomes part of the cluster. The CSV is produced by the
// deployment tooling in opic-3fs (deploy/data_placement); the operator only
// transports and applies it, it never invents chain placement.
type ChainTableSource struct {
	// ConfigMapName is a ConfigMap in the same namespace as the resource.
	// +kubebuilder:validation:MinLength=1
	ConfigMapName string `json:"configMapName,omitempty"`

	// Key is the CSV file name inside the ConfigMap.
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key,omitempty"`

	// Inline is the CSV content, for small tables and tests.
	Inline string `json:"inline,omitempty"`
}

// NewTarget is one target to create on the replacement node.
type NewTarget struct {
	// TargetID is the new target id.
	TargetID int64 `json:"targetID"`
	// DiskIndex is the data disk index (0..N-1) as the chart mounted it.
	DiskIndex int32 `json:"diskIndex"`
	// ChainID is the chain the target joins; it must exist in the uploaded
	// chain table.
	ChainID int64 `json:"chainID"`
}

// ThreeFSStorageReplacementSpec describes a single storage node swap:
// spare node in, old node drained and removed.
type ThreeFSStorageReplacementSpec struct {
	// ClusterRef points at the ThreeFSCluster in the same namespace.
	ClusterRef corev1.LocalObjectReference `json:"clusterRef"`

	// OldNodeID and OldNodeType identify the node being replaced.
	OldNodeID   int32  `json:"oldNodeID"`
	OldNodeType string `json:"oldNodeType,omitempty"`

	// TargetIDs are the targets on the old node. Empty means "discover every
	// target whose nodeId matches OldNodeID".
	TargetIDs []int64 `json:"targetIDs,omitempty"`

	// NewNodeID is the spare node, already registered by storage_main.
	NewNodeID int32 `json:"newNodeID"`

	// ChainTable is required unless the chains already contain the new targets.
	ChainTable ChainTableSource `json:"chainTable,omitempty"`

	// NewTargets are the targets to create on the spare node.
	NewTargets []NewTarget `json:"newTargets,omitempty"`

	// AllowDegradedChains permits offlining a target whose chain would keep no
	// other serving replica. Default false: the operator refuses.
	// +kubebuilder:default=false
	AllowDegradedChains bool `json:"allowDegradedChains,omitempty"`

	// Force passes --force to offline-target / remove-target.
	// +kubebuilder:default=false
	Force bool `json:"force,omitempty"`

	// DryRun stops after preflight and records the plan in status.
	// +kubebuilder:default=false
	DryRun bool `json:"dryRun,omitempty"`

	// PauseSeconds is the wait between phases (gives the scheduler time to
	// rebalance and the operator time to observe).
	// +kubebuilder:default=30
	PauseSeconds int32 `json:"pauseSeconds,omitempty"`
}

// StepStatus is one executed (or planned) action.
type StepStatus struct {
	// Name is a stable identifier, e.g. "upload-chain-table".
	Name string `json:"name"`
	// State is Planned, Running, Done, Skipped or Failed.
	State string `json:"state"`
	// Detail is free-form context (command, target id, error).
	Detail     string       `json:"detail,omitempty"`
	StartedAt  *metav1.Time `json:"startedAt,omitempty"`
	FinishedAt *metav1.Time `json:"finishedAt,omitempty"`
}

const (
	ReplacementPhasePending      = "Pending"
	ReplacementPhaseValidating   = "Validating"
	ReplacementPhaseUploadChains = "UploadingChainTable"
	ReplacementPhaseCreateTarget = "CreatingTargets"
	ReplacementPhaseWaitNew      = "WaitingNewTargets"
	ReplacementPhaseOfflining    = "Offlining"
	ReplacementPhaseWaitOffline  = "WaitingOffline"
	ReplacementPhaseRemoving     = "Removing"
	ReplacementPhaseUnregister   = "Unregistering"
	ReplacementPhaseSucceeded    = "Succeeded"
	ReplacementPhaseFailed       = "Failed"
	ReplacementPhaseBlocked      = "Blocked"
)

// ThreeFSStorageReplacementStatus reports replacement progress.
type ThreeFSStorageReplacementStatus struct {
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	Phase string `json:"phase,omitempty"`

	// Steps is the ordered audit trail, also used for idempotency.
	Steps []StepStatus `json:"steps,omitempty"`

	// OfflinedTargets and RemovedTargets make resumption deterministic.
	OfflinedTargets []int64 `json:"offlinedTargets,omitempty"`
	RemovedTargets  []int64 `json:"removedTargets,omitempty"`

	// PlannedTargets is the offline set frozen during Validating. Recomputing it
	// after a partial offline would no longer describe the original plan.
	PlannedTargets []int64 `json:"plannedTargets,omitempty"`
	// PlannedChains is the affected chain set, for audit.
	PlannedChains []int64 `json:"plannedChains,omitempty"`

	Conditions     []metav1.Condition `json:"conditions,omitempty"`
	StartedAt      *metav1.Time       `json:"startedAt,omitempty"`
	CompletionTime *metav1.Time       `json:"completionTime,omitempty"`
	Message        string             `json:"message,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=threefsstoragereplacements,scope=Namespaced,shortName=tfsr
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="OldNode",type=integer,JSONPath=`.spec.oldNodeID`
// +kubebuilder:printcolumn:name="NewNode",type=integer,JSONPath=`.spec.newNodeID`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ThreeFSStorageReplacement is the Schema for the threefsstoragereplacements API.
type ThreeFSStorageReplacement struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ThreeFSStorageReplacementSpec   `json:"spec,omitempty"`
	Status ThreeFSStorageReplacementStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ThreeFSStorageReplacementList contains a list of ThreeFSStorageReplacement.
type ThreeFSStorageReplacementList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ThreeFSStorageReplacement `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ThreeFSStorageReplacement{}, &ThreeFSStorageReplacementList{})
}

// StepState values.
const (
	StepPlanned = "Planned"
	StepRunning = "Running"
	StepDone    = "Done"
	StepSkipped = "Skipped"
	StepFailed  = "Failed"
)

// FindStep returns the step with the given name.
func (s *ThreeFSStorageReplacementStatus) FindStep(name string) (int, *StepStatus) {
	for i := range s.Steps {
		if s.Steps[i].Name == name {
			return i, &s.Steps[i]
		}
	}
	return -1, nil
}
