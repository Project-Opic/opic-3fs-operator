package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// AdminCLISpec describes how the operator reaches the 3FS admin CLI. All calls
// are made by exec into a long-running admin-cli pod created by the chart; the
// operator never installs a second client and never mounts cluster secrets.
type AdminCLISpec struct {
	// PodName is the admin-cli pod in the cluster namespace.
	// +kubebuilder:default="admin-cli-3fs"
	PodName string `json:"podName,omitempty"`

	// Container is the container to exec into.
	// +kubebuilder:default="admin-cli"
	Container string `json:"container,omitempty"`

	// ConfigPath is the admin_cli config file inside the pod.
	// +kubebuilder:default="/etc/3fs/admin_cli.toml"
	ConfigPath string `json:"configPath,omitempty"`

	// TokenSecretName is the secret holding the root user token.
	// +kubebuilder:default="root-token-3fs"
	TokenSecretName string `json:"tokenSecretName,omitempty"`

	// TokenSecretKey is the key inside TokenSecretName.
	// +kubebuilder:default="token"
	TokenSecretKey string `json:"tokenSecretKey,omitempty"`

	// TimeoutSeconds bounds a single admin_cli invocation.
	// +kubebuilder:default=30
	// +kubebuilder:validation:Minimum=1
	TimeoutSeconds int32 `json:"timeoutSeconds,omitempty"`
}

// ComponentRef points at a workload component that the chart deployed.
type ComponentRef struct {
	// Name is the logical component name: mgmtd, meta, storage, fuse.
	// +kubebuilder:validation:Enum=mgmtd;meta;storage;fuse
	Name string `json:"name"`

	// Kind is the workload kind that runs this component.
	// +kubebuilder:validation:Enum=StatefulSet;DaemonSet
	Kind string `json:"kind"`

	// Container is the container name inside the pod that runs the 3FS binary.
	// Defaults to the component name (the chart names containers that way).
	Container string `json:"container,omitempty"`

	// Selector matches the pods of this component.
	Selector map[string]string `json:"selector"`
}

// StorageSpec carries the storage topology facts the operator must respect when
// it offlines or rebuilds targets.
type StorageSpec struct {
	// TargetPaths are the data mount points on each storage node.
	TargetPaths []string `json:"targetPaths,omitempty"`

	// TargetsPerDisk is the number of targets per data disk.
	// +kubebuilder:default=16
	// +kubebuilder:validation:Minimum=1
	TargetsPerDisk int32 `json:"targetsPerDisk,omitempty"`

	// Replica is the chain replication factor (RF).
	// +kubebuilder:default=2
	// +kubebuilder:validation:Minimum=1
	Replica int32 `json:"replica,omitempty"`

	// BackupNodeLabel marks nodes that may join the cluster as spares during a
	// storage replacement. Defaults to the label the OPIC runbook uses.
	// +kubebuilder:default="threefs.opic.io/backup-storage-node"
	BackupNodeLabel string `json:"backupNodeLabel,omitempty"`
}

// DataPlacementSpec is the placement contract the operator verifies after day-2
// actions.
type DataPlacementSpec struct {
	// ReplicationFactor is the expected chain replication factor.
	// +kubebuilder:default=2
	// +kubebuilder:validation:Minimum=1
	ReplicationFactor int32 `json:"replicationFactor,omitempty"`

	// StripeSize is the expected stripe size.
	// +kubebuilder:default=16
	StripeSize int32 `json:"stripeSize,omitempty"`

	// ChainTableID is the chain table id the cluster runs on.
	// +kubebuilder:default=1
	ChainTableID int32 `json:"chainTableID,omitempty"`
}

// UpgradePolicy bounds how aggressive a ThreeFSUpgrade may be.
type UpgradePolicy struct {
	// BatchSize is the number of pods updated per batch.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	BatchSize int32 `json:"batchSize,omitempty"`

	// PauseSeconds is the wait between batches.
	// +kubebuilder:default=30
	PauseSeconds int32 `json:"pauseSeconds,omitempty"`

	// RequireHealthyTargets blocks an upgrade while any target is not UPTODATE.
	// +kubebuilder:default=true
	RequireHealthyTargets bool `json:"requireHealthyTargets,omitempty"`
}

// ThreeFSClusterSpec attaches the operator to a 3FS cluster that the Helm chart
// already runs. The operator never creates mgmtd/meta/storage/fuse workloads.
type ThreeFSClusterSpec struct {
	// ClusterID is the 3FS cluster id (admin_cli --config.cluster_id).
	// +kubebuilder:default="containerized"
	ClusterID string `json:"clusterID"`

	// ImagePrefix is the registry repository prefix, e.g.
	// registry.example.com/opic. Component images are <prefix>/3fs-<component>:<tag>.
	ImagePrefix string `json:"imagePrefix"`

	AdminCLI AdminCLISpec `json:"adminCLI,omitempty"`

	// Components lists the workloads that make up the cluster.
	// +kubebuilder:validation:MinItems=1
	Components []ComponentRef `json:"components"`

	Storage StorageSpec `json:"storage,omitempty"`

	DataPlacement DataPlacementSpec `json:"dataPlacement,omitempty"`

	UpgradePolicy UpgradePolicy `json:"upgradePolicy,omitempty"`

	// ProbeIntervalSeconds is how often the operator refreshes cluster status.
	// +kubebuilder:default=60
	// +kubebuilder:validation:Minimum=10
	ProbeIntervalSeconds int32 `json:"probeIntervalSeconds,omitempty"`
}

// NodeStatus is a normalised view of admin_cli list-nodes.
type NodeStatus struct {
	ID       int32  `json:"id"`
	Type     string `json:"type"`
	State    string `json:"state"`
	Hostname string `json:"hostname"`
	Version  string `json:"version,omitempty"`
}

// TargetSummary aggregates admin_cli list-targets and list-chains.
type TargetSummary struct {
	Total    int32 `json:"total"`
	Serving  int32 `json:"serving"`
	Uptodate int32 `json:"uptodate"`
	Offline  int32 `json:"offline"`
	Chains   int32 `json:"chains"`
}

// ThreeFSClusterStatus is the observed day-2 state of the cluster.
type ThreeFSClusterStatus struct {
	// ObservedGeneration is the spec generation this status reflects.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Phase is Ready, Degraded, Unknown or Error.
	Phase string `json:"phase,omitempty"`

	// Version is the ReleaseVersion reported by list-nodes.
	Version string `json:"version,omitempty"`

	// Nodes is the per-node view.
	Nodes []NodeStatus `json:"nodes,omitempty"`

	// Targets is the aggregate target and chain view.
	Targets TargetSummary `json:"targets,omitempty"`

	// Conditions follow the standard Kubernetes condition model.
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// LastProbeTime is when the last successful probe finished.
	LastProbeTime *metav1.Time `json:"lastProbeTime,omitempty"`
}

const (
	// ClusterPhaseReady means every node is connected, every target is
	// SERVING+UPTODATE and the version is uniform.
	ClusterPhaseReady = "Ready"
	// ClusterPhaseDegraded means the cluster answers but is not fully healthy.
	ClusterPhaseDegraded = "Degraded"
	// ClusterPhaseUnknown means the probe did not produce a complete picture.
	ClusterPhaseUnknown = "Unknown"
	// ClusterPhaseError means the admin CLI could not be reached.
	ClusterPhaseError = "Error"

	// ConditionProbeSucceeded reports whether the last admin_cli probe worked.
	ConditionProbeSucceeded = "ProbeSucceeded"
	// ConditionTargetsHealthy reports whether every target is UPTODATE.
	ConditionTargetsHealthy = "TargetsHealthy"
	// ConditionNodesHealthy reports whether every node is HEARTBEAT_CONNECTED
	// (a mgmtd in PRIMARY_MGMTD also counts as healthy).
	ConditionNodesHealthy = "NodesHealthy"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=threefsclusters,scope=Namespaced,shortName=tfsc
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Version",type=string,JSONPath=`.status.version`
// +kubebuilder:printcolumn:name="Targets",type=string,JSONPath=`.status.targets.uptodate`
// +kubebuilder:printcolumn:name="Chains",type=integer,JSONPath=`.status.targets.chains`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ThreeFSCluster is the Schema for the threefsclusters API.
type ThreeFSCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ThreeFSClusterSpec   `json:"spec,omitempty"`
	Status ThreeFSClusterStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ThreeFSClusterList contains a list of ThreeFSCluster.
type ThreeFSClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ThreeFSCluster `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ThreeFSCluster{}, &ThreeFSClusterList{})
}

// ComponentByName returns the component definition for name.
func (s *ThreeFSClusterSpec) ComponentByName(name string) (ComponentRef, bool) {
	for _, c := range s.Components {
		if c.Name == name {
			return c, true
		}
	}
	return ComponentRef{}, false
}
