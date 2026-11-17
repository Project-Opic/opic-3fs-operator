package controller

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
	"github.com/Project-Opic/opic-3fs-operator/internal/plan"
)

// ClusterReconciler probes a chart-managed 3FS cluster and publishes a
// normalised day-2 view (nodes, targets, chains, version) on the CR status.
// It never mutates the cluster.
type ClusterReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Runners RunnerFactory
	// Now is overridable in tests; defaults to time.Now.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=storage.opic.io,resources=threefsclusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=storage.opic.io,resources=threefsclusters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods/exec,verbs=create
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups=apps,resources=statefulsets;daemonsets,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile implements reconcile.Reconciler.
func (r *ClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var cluster storagev1alpha1.ThreeFSCluster
	if err := r.Get(ctx, req.NamespacedName, &cluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !cluster.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	interval := secondsOrDefault(cluster.Spec.ProbeIntervalSeconds, 60)
	status, err := r.probe(ctx, &cluster)
	if err != nil {
		log.Error(err, "3FS probe failed")
		now := r.now()
		status.ObservedGeneration = cluster.Generation
		status.Phase = storagev1alpha1.ClusterPhaseError
		status.LastProbeTime = &metav1.Time{Time: now}
		setCondition(&status.Conditions, cluster.Generation, conditionProbeSucceeded,
			metav1.ConditionFalse, "ProbeFailed", err.Error())
		if updateErr := r.writeStatus(ctx, &cluster, status); updateErr != nil {
			return ctrl.Result{}, updateErr
		}
		// Keep retrying on the probe interval rather than hot-looping: a missing
		// admin-cli pod is an operational fact, not a transient API error.
		return ctrl.Result{RequeueAfter: interval}, nil
	}

	status.ObservedGeneration = cluster.Generation
	status.LastProbeTime = &metav1.Time{Time: r.now()}
	status.Phase = storagev1alpha1.ClusterPhaseReady

	unhealthy := plan.UnhealthyTargets(status.targets)
	if len(unhealthy) > 0 {
		status.Phase = storagev1alpha1.ClusterPhaseDegraded
		setCondition(&status.Conditions, cluster.Generation, conditionTargetsHealthy,
			metav1.ConditionFalse, "TargetsUnhealthy",
			fmt.Sprintf("%d/%d targets are not SERVING+UPTODATE", len(unhealthy), status.Targets.Total))
	} else {
		setCondition(&status.Conditions, cluster.Generation, conditionTargetsHealthy,
			metav1.ConditionTrue, "AllTargetsHealthy", "every target is SERVING+UPTODATE")
	}

	if !plan.NodesHealthy(status.nodes) {
		status.Phase = storagev1alpha1.ClusterPhaseDegraded
		setCondition(&status.Conditions, cluster.Generation, conditionNodesHealthy,
			metav1.ConditionFalse, "NodesUnhealthy", "at least one node is not HEARTBEAT_CONNECTED")
	} else {
		setCondition(&status.Conditions, cluster.Generation, conditionNodesHealthy,
			metav1.ConditionTrue, "AllNodesConnected", "every node is HEARTBEAT_CONNECTED (or PRIMARY_MGMTD)")
	}

	setCondition(&status.Conditions, cluster.Generation, conditionProbeSucceeded,
		metav1.ConditionTrue, "ProbeOK", "admin_cli list-nodes/list-targets/list-chains succeeded")

	if err := r.writeStatus(ctx, &cluster, status); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: interval}, nil
}

// probeStatus carries both the CRD-facing status and the raw rows the other
// reconcilers need, so probe() can be reused without re-parsing.
type probeStatus struct {
	storagev1alpha1.ThreeFSClusterStatus
	nodes   []admincli.Node
	targets []admincli.Target
	chains  []admincli.Chain
}

func (r *ClusterReconciler) probe(ctx context.Context, cluster *storagev1alpha1.ThreeFSCluster) (probeStatus, error) {
	if r.Runners == nil {
		return probeStatus{}, fmt.Errorf("no runner factory configured")
	}
	runner, err := r.Runners.RunnerFor(ctx, cluster)
	if err != nil {
		return probeStatus{}, err
	}

	nodeOut, err := runner.Run(ctx, admincli.ListNodes()...)
	if err != nil {
		return probeStatus{}, fmt.Errorf("list-nodes: %w", err)
	}
	nodes, err := admincli.ParseNodes(nodeOut)
	if err != nil {
		return probeStatus{}, fmt.Errorf("list-nodes: %w", err)
	}

	targetOut, err := runner.Run(ctx, admincli.ListTargets()...)
	if err != nil {
		return probeStatus{}, fmt.Errorf("list-targets: %w", err)
	}
	targets, err := admincli.ParseTargets(targetOut)
	if err != nil {
		return probeStatus{}, fmt.Errorf("list-targets: %w", err)
	}

	chainOut, err := runner.Run(ctx, admincli.ListChains()...)
	if err != nil {
		return probeStatus{}, fmt.Errorf("list-chains: %w", err)
	}
	chains, err := admincli.ParseChains(chainOut)
	if err != nil {
		return probeStatus{}, fmt.Errorf("list-chains: %w", err)
	}

	summary := plan.SummariseTargets(targets)
	summary.Chains = int32(len(chains))

	status := probeStatus{
		ThreeFSClusterStatus: storagev1alpha1.ThreeFSClusterStatus{
			Version: admincli.ReleaseVersion(nodes),
			Targets: storagev1alpha1.TargetSummary{
				Total:    summary.Total,
				Serving:  summary.Serving,
				Uptodate: summary.Uptodate,
				Offline:  summary.Offline,
				Chains:   summary.Chains,
			},
		},
		nodes:   nodes,
		targets: targets,
		chains:  chains,
	}
	for _, n := range nodes {
		status.Nodes = append(status.Nodes, storagev1alpha1.NodeStatus{
			ID: int32(n.ID), Type: n.Type, State: n.State, Hostname: n.Hostname, Version: n.Version,
		})
	}
	return status, nil
}

func (r *ClusterReconciler) writeStatus(ctx context.Context, cluster *storagev1alpha1.ThreeFSCluster, status probeStatus) error {
	cluster.Status = status.ThreeFSClusterStatus
	return r.Status().Update(ctx, cluster)
}

func (r *ClusterReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// SetupWithManager registers the controller.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&storagev1alpha1.ThreeFSCluster{}).
		Named("threefscluster").
		Complete(r)
}
