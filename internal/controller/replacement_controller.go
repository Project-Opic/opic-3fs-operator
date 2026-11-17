package controller

import (
	"context"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
	"github.com/Project-Opic/opic-3fs-operator/internal/plan"
)

const (
	stepValidate      = "validate"
	stepUploadChain   = "upload-chain-table"
	stepCreateTargets = "create-targets"
	stepWaitNew       = "wait-new-targets"
	stepOffline       = "offline-targets"
	stepWaitOffline   = "wait-offline"
	stepRemoveTargets = "remove-targets"
	stepUnregister    = "unregister-node"
)

// StorageReplacementReconciler drains one storage node and lets a spare take
// its targets over. It executes exactly one phase per reconcile and records
// every action, so a crash or a lost lease resumes from status rather than
// re-running a destructive command.
type StorageReplacementReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Runners RunnerFactory
}

// +kubebuilder:rbac:groups=storage.opic.io,resources=threefsstoragereplacements,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=storage.opic.io,resources=threefsstoragereplacements/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=storage.opic.io,resources=threefsclusters,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch

// Reconcile implements reconcile.Reconciler.
func (r *StorageReplacementReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var repl storagev1alpha1.ThreeFSStorageReplacement
	if err := r.Get(ctx, req.NamespacedName, &repl); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !repl.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	switch repl.Status.Phase {
	case storagev1alpha1.ReplacementPhaseSucceeded, storagev1alpha1.ReplacementPhaseFailed:
		return ctrl.Result{}, nil
	}

	var cluster storagev1alpha1.ThreeFSCluster
	key := types.NamespacedName{Namespace: repl.Namespace, Name: repl.Spec.ClusterRef.Name}
	if err := r.Get(ctx, key, &cluster); err != nil {
		if client.IgnoreNotFound(err) == nil {
			return r.failReplacement(ctx, &repl, fmt.Errorf("clusterRef %q not found in namespace %q", repl.Spec.ClusterRef.Name, repl.Namespace))
		}
		return ctrl.Result{}, err
	}

	if repl.Status.Phase == "" {
		repl.Status.Phase = storagev1alpha1.ReplacementPhasePending
		now := metav1.Now()
		repl.Status.StartedAt = &now
		return ctrl.Result{Requeue: true}, r.updateReplacementStatus(ctx, &repl)
	}
	if repl.Status.ObservedGeneration != repl.Generation {
		// Spec edits are not supported mid-flight: the plan is frozen in status.
		if repl.Status.Phase != storagev1alpha1.ReplacementPhasePending {
			return r.failReplacement(ctx, &repl, fmt.Errorf("spec changed during an in-flight replacement (generation %d → %d); finish or delete the resource", repl.Status.ObservedGeneration, repl.Generation))
		}
		repl.Status.ObservedGeneration = repl.Generation
	}

	if r.Runners == nil {
		return r.failReplacement(ctx, &repl, fmt.Errorf("no runner factory configured"))
	}
	runner, err := r.Runners.RunnerFor(ctx, &cluster)
	if err != nil {
		return r.failReplacement(ctx, &repl, fmt.Errorf("build admin-cli runner: %w", err))
	}

	pause := secondsOrDefault(repl.Spec.PauseSeconds, 30)
	next, wait, err := r.advance(ctx, &repl, runner, pause)
	if err != nil {
		log.Error(err, "storage replacement failed", "phase", repl.Status.Phase)
		return r.failReplacement(ctx, &repl, err)
	}
	if next != "" {
		repl.Status.Phase = next
	}
	if wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, r.updateReplacementStatus(ctx, &repl)
	}
	// Requeue immediately to run the next phase; each phase writes status, so a
	// crash loop cannot skip an audit step.
	return ctrl.Result{Requeue: true}, r.updateReplacementStatus(ctx, &repl)
}

// advance runs the current phase and returns the next phase (if it changes)
// and a wait duration (when the phase is polling).
func (r *StorageReplacementReconciler) advance(
	ctx context.Context,
	repl *storagev1alpha1.ThreeFSStorageReplacement,
	runner admincli.Runner,
	pause time.Duration,
) (next string, wait time.Duration, err error) {
	switch repl.Status.Phase {
	case storagev1alpha1.ReplacementPhasePending:
		return storagev1alpha1.ReplacementPhaseValidating, 0, nil

	case storagev1alpha1.ReplacementPhaseValidating:
		return r.validate(ctx, repl, runner)

	case storagev1alpha1.ReplacementPhaseUploadChains:
		return r.uploadChainTable(ctx, repl, runner)

	case storagev1alpha1.ReplacementPhaseCreateTarget:
		return r.createTargets(ctx, repl, runner)

	case storagev1alpha1.ReplacementPhaseWaitNew:
		return r.waitNewTargets(ctx, repl, runner, pause)

	case storagev1alpha1.ReplacementPhaseOfflining:
		return r.offlineTargets(ctx, repl, runner)

	case storagev1alpha1.ReplacementPhaseWaitOffline:
		return r.waitOffline(ctx, repl, runner, pause)

	case storagev1alpha1.ReplacementPhaseRemoving:
		return r.removeTargets(ctx, repl, runner)

	case storagev1alpha1.ReplacementPhaseUnregister:
		return r.unregisterNode(ctx, repl, runner)

	case storagev1alpha1.ReplacementPhaseBlocked:
		return "", pause, nil

	default:
		return "", 0, fmt.Errorf("unknown phase %q", repl.Status.Phase)
	}
}

func (r *StorageReplacementReconciler) validate(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, runner admincli.Runner) (string, time.Duration, error) {
	nodes, targets, chains, err := probe(ctx, runner)
	if err != nil {
		return "", 0, err
	}
	found := false
	for _, n := range nodes {
		if n.ID == uint32(repl.Spec.NewNodeID) {
			found = true
			break
		}
	}
	if !found {
		return "", 0, fmt.Errorf("new node %d is not registered with the cluster; start storage_main on the spare node first", repl.Spec.NewNodeID)
	}

	validated, err := plan.ValidateReplacement(plan.ReplacementOptions{
		OldNodeID:           uint32(repl.Spec.OldNodeID),
		NewNodeID:           uint32(repl.Spec.NewNodeID),
		SelectedTargets:     toUint64IDs(repl.Spec.TargetIDs),
		AllowDegradedChains: repl.Spec.AllowDegradedChains,
	}, targets)
	if err != nil {
		return "", 0, err
	}
	if err := plan.ValidateNewTargets(newTargetRefs(repl.Spec.NewTargets), targets, chains); err != nil {
		return "", 0, err
	}
	if repl.Spec.OldNodeType != "" {
		for _, n := range nodes {
			if n.ID == uint32(repl.Spec.OldNodeID) && n.Type != repl.Spec.OldNodeType {
				return "", 0, fmt.Errorf("old node %d has type %s, spec says %s", n.ID, n.Type, repl.Spec.OldNodeType)
			}
		}
	}

	repl.Status.PlannedTargets = make([]int64, 0, len(validated.Targets))
	for _, t := range validated.Targets {
		repl.Status.PlannedTargets = append(repl.Status.PlannedTargets, int64(t.ID))
	}
	repl.Status.PlannedChains = make([]int64, 0, len(validated.Chains))
	for _, id := range validated.Chains {
		repl.Status.PlannedChains = append(repl.Status.PlannedChains, int64(id))
	}
	detail := fmt.Sprintf("node %d → %d, %d target(s) on %d chain(s), %d new target(s)",
		repl.Spec.OldNodeID, repl.Spec.NewNodeID, len(validated.Targets), len(validated.Chains), len(repl.Spec.NewTargets))
	if len(validated.Warnings) > 0 {
		detail += fmt.Sprintf("; warnings: %v", validated.Warnings)
	}
	r.recordStep(repl, stepValidate, storagev1alpha1.StepDone, detail)
	setCondition(&repl.Status.Conditions, repl.Generation, conditionProgressing,
		metav1.ConditionTrue, "Validated", detail)
	repl.Status.Message = detail

	if repl.Spec.DryRun {
		repl.Status.Phase = storagev1alpha1.ReplacementPhaseSucceeded
		finished := metav1.Now()
		repl.Status.CompletionTime = &finished
		repl.Status.Message = "dry run: " + detail
		setCondition(&repl.Status.Conditions, repl.Generation, conditionProgressing,
			metav1.ConditionFalse, "DryRun", repl.Status.Message)
		setCondition(&repl.Status.Conditions, repl.Generation, conditionComplete,
			metav1.ConditionTrue, "DryRun", repl.Status.Message)
		return "", 0, nil
	}
	return storagev1alpha1.ReplacementPhaseUploadChains, 0, nil
}

func (r *StorageReplacementReconciler) uploadChainTable(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, runner admincli.Runner) (string, time.Duration, error) {
	csv, err := r.chainTableCSV(ctx, repl)
	if err != nil {
		return "", 0, err
	}
	if csv == "" {
		r.recordStep(repl, stepUploadChain, storagev1alpha1.StepSkipped, "no chain table source: chains are assumed to already contain the new targets")
		return storagev1alpha1.ReplacementPhaseCreateTarget, 0, nil
	}
	const path = "/tmp/opic-chain-table.csv"
	if _, err := runner.Exec(ctx, []string{"sh", "-c", "cat > " + path}, []byte(csv)); err != nil {
		return "", 0, fmt.Errorf("write chain table into admin-cli pod: %w", err)
	}
	if _, err := runner.Run(ctx, admincli.UploadChains(path)...); err != nil {
		return "", 0, fmt.Errorf("upload-chains: %w", err)
	}
	r.recordStep(repl, stepUploadChain, storagev1alpha1.StepDone, "uploaded chain table from the spec source")
	return storagev1alpha1.ReplacementPhaseCreateTarget, 0, nil
}

func (r *StorageReplacementReconciler) createTargets(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, runner admincli.Runner) (string, time.Duration, error) {
	if len(repl.Spec.NewTargets) == 0 {
		r.recordStep(repl, stepCreateTargets, storagev1alpha1.StepSkipped, "spec.newTargets is empty: the spare already carries its targets")
		return storagev1alpha1.ReplacementPhaseOfflining, 0, nil
	}
	_, targets, _, err := probe(ctx, runner)
	if err != nil {
		return "", 0, err
	}
	existing := make(map[int64]struct{}, len(targets))
	for _, t := range targets {
		existing[int64(t.ID)] = struct{}{}
	}
	for _, nt := range repl.Spec.NewTargets {
		if _, ok := existing[nt.TargetID]; ok {
			r.recordStep(repl, stepCreateTargets, storagev1alpha1.StepDone,
				fmt.Sprintf("target %d already exists", nt.TargetID))
			continue
		}
		if _, err := runner.Run(ctx, admincli.CreateTarget(uint32(repl.Spec.NewNodeID), uint32(nt.DiskIndex), uint64(nt.TargetID), uint64(nt.ChainID))...); err != nil {
			return "", 0, fmt.Errorf("create-target %d: %w", nt.TargetID, err)
		}
	}
	r.recordStep(repl, stepCreateTargets, storagev1alpha1.StepDone,
		fmt.Sprintf("ensured %d target(s) on node %d", len(repl.Spec.NewTargets), repl.Spec.NewNodeID))
	return storagev1alpha1.ReplacementPhaseWaitNew, 0, nil
}

func (r *StorageReplacementReconciler) waitNewTargets(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, runner admincli.Runner, pause time.Duration) (string, time.Duration, error) {
	if len(repl.Spec.NewTargets) == 0 {
		r.recordStep(repl, stepWaitNew, storagev1alpha1.StepSkipped, "no new targets to wait for")
		return storagev1alpha1.ReplacementPhaseOfflining, 0, nil
	}
	_, targets, _, err := probe(ctx, runner)
	if err != nil {
		return "", 0, err
	}
	byID := make(map[uint64]admincli.Target, len(targets))
	for _, t := range targets {
		byID[t.ID] = t
	}
	pending := 0
	for _, nt := range repl.Spec.NewTargets {
		t, ok := byID[uint64(nt.TargetID)]
		if !ok || !t.Healthy() {
			pending++
		}
	}
	if pending > 0 {
		repl.Status.Message = fmt.Sprintf("%d/%d new target(s) not yet SERVING+UPTODATE", pending, len(repl.Spec.NewTargets))
		r.recordStep(repl, stepWaitNew, storagev1alpha1.StepRunning, repl.Status.Message)
		return "", pause, nil
	}
	r.recordStep(repl, stepWaitNew, storagev1alpha1.StepDone, "all new targets are SERVING+UPTODATE")
	return storagev1alpha1.ReplacementPhaseOfflining, 0, nil
}

func (r *StorageReplacementReconciler) offlineTargets(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, runner admincli.Runner) (string, time.Duration, error) {
	_, targets, _, err := probe(ctx, runner)
	if err != nil {
		return "", 0, err
	}
	planned, err := plannedTargets(repl, targets)
	if err != nil {
		return "", 0, err
	}
	// Re-check survivability against the live view: a replica may have degraded
	// between Validating and now.
	if _, err := plan.ValidateReplacement(plan.ReplacementOptions{
		OldNodeID:           uint32(repl.Spec.OldNodeID),
		NewNodeID:           uint32(repl.Spec.NewNodeID),
		SelectedTargets:     toUint64IDs(repl.Status.PlannedTargets),
		AllowDegradedChains: repl.Spec.AllowDegradedChains,
	}, targets); err != nil {
		return "", 0, fmt.Errorf("pre-offline re-check: %w", err)
	}
	done := make(map[int64]struct{}, len(repl.Status.OfflinedTargets))
	for _, id := range repl.Status.OfflinedTargets {
		done[id] = struct{}{}
	}
	for _, t := range planned {
		if _, ok := done[int64(t.ID)]; ok {
			continue
		}
		if t.PublicState == "OFFLINE" {
			repl.Status.OfflinedTargets = append(repl.Status.OfflinedTargets, int64(t.ID))
			continue
		}
		nodeID := t.NodeID
		if _, err := runner.Run(ctx, admincli.OfflineTarget(t.ID, &nodeID, repl.Spec.Force)...); err != nil {
			return "", 0, fmt.Errorf("offline-target %d: %w", t.ID, err)
		}
		repl.Status.OfflinedTargets = append(repl.Status.OfflinedTargets, int64(t.ID))
	}
	r.recordStep(repl, stepOffline, storagev1alpha1.StepDone,
		fmt.Sprintf("offlined %d target(s) on node %d", len(planned), repl.Spec.OldNodeID))
	return storagev1alpha1.ReplacementPhaseWaitOffline, 0, nil
}

func (r *StorageReplacementReconciler) waitOffline(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, runner admincli.Runner, pause time.Duration) (string, time.Duration, error) {
	_, targets, _, err := probe(ctx, runner)
	if err != nil {
		return "", 0, err
	}
	byID := make(map[uint64]admincli.Target, len(targets))
	for _, t := range targets {
		byID[t.ID] = t
	}
	pending := 0
	for _, id := range repl.Status.PlannedTargets {
		t, ok := byID[uint64(id)]
		if ok && t.PublicState != "OFFLINE" {
			pending++
		}
	}
	if pending > 0 {
		repl.Status.Message = fmt.Sprintf("%d target(s) still not OFFLINE", pending)
		r.recordStep(repl, stepWaitOffline, storagev1alpha1.StepRunning, repl.Status.Message)
		return "", pause, nil
	}
	r.recordStep(repl, stepWaitOffline, storagev1alpha1.StepDone, "all planned targets are OFFLINE")
	return storagev1alpha1.ReplacementPhaseRemoving, 0, nil
}

func (r *StorageReplacementReconciler) removeTargets(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, runner admincli.Runner) (string, time.Duration, error) {
	_, targets, _, err := probe(ctx, runner)
	if err != nil {
		return "", 0, err
	}
	existing := make(map[uint64]struct{}, len(targets))
	for _, t := range targets {
		existing[t.ID] = struct{}{}
	}
	done := make(map[int64]struct{}, len(repl.Status.RemovedTargets))
	for _, id := range repl.Status.RemovedTargets {
		done[id] = struct{}{}
	}
	for _, id := range repl.Status.PlannedTargets {
		if _, ok := done[id]; ok {
			continue
		}
		if _, stillThere := existing[uint64(id)]; !stillThere {
			repl.Status.RemovedTargets = append(repl.Status.RemovedTargets, id)
			continue
		}
		if _, err := runner.Run(ctx, admincli.RemoveTarget(uint32(repl.Spec.OldNodeID), uint64(id), repl.Spec.Force)...); err != nil {
			return "", 0, fmt.Errorf("remove-target %d: %w", id, err)
		}
		repl.Status.RemovedTargets = append(repl.Status.RemovedTargets, id)
	}
	r.recordStep(repl, stepRemoveTargets, storagev1alpha1.StepDone,
		fmt.Sprintf("removed %d target(s) from node %d", len(repl.Status.PlannedTargets), repl.Spec.OldNodeID))
	return storagev1alpha1.ReplacementPhaseUnregister, 0, nil
}

func (r *StorageReplacementReconciler) unregisterNode(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, runner admincli.Runner) (string, time.Duration, error) {
	if repl.Spec.OldNodeType == "" {
		r.recordStep(repl, stepUnregister, storagev1alpha1.StepSkipped, "spec.oldNodeType is empty; node left registered")
	} else {
		if _, err := runner.Run(ctx, admincli.UnregisterNode(uint32(repl.Spec.OldNodeID), repl.Spec.OldNodeType)...); err != nil {
			return "", 0, fmt.Errorf("unregister-node %d: %w", repl.Spec.OldNodeID, err)
		}
		r.recordStep(repl, stepUnregister, storagev1alpha1.StepDone,
			fmt.Sprintf("unregistered node %d (%s)", repl.Spec.OldNodeID, repl.Spec.OldNodeType))
	}
	finished := metav1.Now()
	repl.Status.CompletionTime = &finished
	repl.Status.Message = fmt.Sprintf("storage node %d replaced by %d", repl.Spec.OldNodeID, repl.Spec.NewNodeID)
	setCondition(&repl.Status.Conditions, repl.Generation, conditionProgressing,
		metav1.ConditionFalse, "ReplacementComplete", repl.Status.Message)
	setCondition(&repl.Status.Conditions, repl.Generation, conditionComplete,
		metav1.ConditionTrue, "ReplacementComplete", repl.Status.Message)
	return storagev1alpha1.ReplacementPhaseSucceeded, 0, nil
}

func (r *StorageReplacementReconciler) chainTableCSV(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement) (string, error) {
	src := repl.Spec.ChainTable
	if src.Inline != "" {
		return src.Inline, nil
	}
	if src.ConfigMapName == "" {
		return "", nil
	}
	var cm corev1.ConfigMap
	key := types.NamespacedName{Namespace: repl.Namespace, Name: src.ConfigMapName}
	if err := r.Get(ctx, key, &cm); err != nil {
		return "", fmt.Errorf("read chain table ConfigMap %s: %w", key, err)
	}
	name := src.Key
	if name == "" {
		return "", fmt.Errorf("chainTable.key is required when chainTable.configMapName is set")
	}
	data, ok := cm.Data[name]
	if !ok {
		if binary, ok := cm.BinaryData[name]; ok {
			return string(binary), nil
		}
		return "", fmt.Errorf("ConfigMap %s has no key %q", key, name)
	}
	return data, nil
}

func (r *StorageReplacementReconciler) recordStep(repl *storagev1alpha1.ThreeFSStorageReplacement, name, state, detail string) {
	now := metav1.Now()
	idx, step := repl.Status.FindStep(name)
	if step == nil {
		step = &storagev1alpha1.StepStatus{Name: name, StartedAt: &now}
		repl.Status.Steps = append(repl.Status.Steps, *step)
		idx = len(repl.Status.Steps) - 1
		step = &repl.Status.Steps[idx]
	}
	step.State = state
	step.Detail = detail
	if state == storagev1alpha1.StepDone || state == storagev1alpha1.StepSkipped || state == storagev1alpha1.StepFailed {
		step.FinishedAt = &now
	}
	repl.Status.Steps[idx] = *step
}

func (r *StorageReplacementReconciler) failReplacement(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement, cause error) (ctrl.Result, error) {
	now := metav1.Now()
	repl.Status.Phase = storagev1alpha1.ReplacementPhaseFailed
	repl.Status.Message = cause.Error()
	if repl.Status.CompletionTime == nil {
		repl.Status.CompletionTime = &now
	}
	// Mark the in-flight step as failed so the audit trail names what broke.
	for i := range repl.Status.Steps {
		if repl.Status.Steps[i].State == storagev1alpha1.StepRunning {
			repl.Status.Steps[i].State = storagev1alpha1.StepFailed
			repl.Status.Steps[i].Detail = cause.Error()
			repl.Status.Steps[i].FinishedAt = &now
		}
	}
	setCondition(&repl.Status.Conditions, repl.Generation, conditionProgressing,
		metav1.ConditionFalse, "ReplacementFailed", cause.Error())
	setCondition(&repl.Status.Conditions, repl.Generation, conditionComplete,
		metav1.ConditionFalse, "ReplacementFailed", cause.Error())
	return ctrl.Result{}, r.updateReplacementStatus(ctx, repl)
}

func (r *StorageReplacementReconciler) updateReplacementStatus(ctx context.Context, repl *storagev1alpha1.ThreeFSStorageReplacement) error {
	repl.Status.ObservedGeneration = repl.Generation
	return r.Status().Update(ctx, repl)
}

// plannedTargets refetches the frozen plan and re-checks that every target is
// still present and belongs to the old node.
func plannedTargets(repl *storagev1alpha1.ThreeFSStorageReplacement, targets []admincli.Target) ([]admincli.Target, error) {
	if len(repl.Status.PlannedTargets) == 0 {
		return nil, fmt.Errorf("no planned targets in status; re-create the resource")
	}
	byID := make(map[uint64]admincli.Target, len(targets))
	for _, t := range targets {
		byID[t.ID] = t
	}
	out := make([]admincli.Target, 0, len(repl.Status.PlannedTargets))
	for _, id := range repl.Status.PlannedTargets {
		t, ok := byID[uint64(id)]
		if !ok {
			// Already removed by an earlier partial run: nothing to offline.
			continue
		}
		if t.NodeID != uint32(repl.Spec.OldNodeID) {
			return nil, fmt.Errorf("planned target %d now belongs to node %d, not %d", id, t.NodeID, repl.Spec.OldNodeID)
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func newTargetRefs(in []storagev1alpha1.NewTarget) []plan.NewTargetRef {
	out := make([]plan.NewTargetRef, 0, len(in))
	for _, nt := range in {
		out = append(out, plan.NewTargetRef{TargetID: uint64(nt.TargetID), ChainID: uint64(nt.ChainID)})
	}
	return out
}

// toUint64IDs converts the CRD's int64 id list into the admin_cli domain type.
func toUint64IDs(in []int64) []uint64 {
	if len(in) == 0 {
		return nil
	}
	out := make([]uint64, 0, len(in))
	for _, id := range in {
		out = append(out, uint64(id))
	}
	return out
}

// probe fetches all three admin_cli views in one go.
func probe(ctx context.Context, runner admincli.Runner) ([]admincli.Node, []admincli.Target, []admincli.Chain, error) {
	nodeOut, err := runner.Run(ctx, admincli.ListNodes()...)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list-nodes: %w", err)
	}
	nodes, err := admincli.ParseNodes(nodeOut)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list-nodes: %w", err)
	}
	targetOut, err := runner.Run(ctx, admincli.ListTargets()...)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list-targets: %w", err)
	}
	targets, err := admincli.ParseTargets(targetOut)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list-targets: %w", err)
	}
	chainOut, err := runner.Run(ctx, admincli.ListChains()...)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list-chains: %w", err)
	}
	chains, err := admincli.ParseChains(chainOut)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list-chains: %w", err)
	}
	return nodes, targets, chains, nil
}

// SetupWithManager registers the controller.
func (r *StorageReplacementReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&storagev1alpha1.ThreeFSStorageReplacement{}).
		Named("threefsstoragereplacement").
		Complete(r)
}
