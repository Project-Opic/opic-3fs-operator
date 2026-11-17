package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
	"github.com/Project-Opic/opic-3fs-operator/internal/plan"
)

// UpgradeReconciler rolls a chart-managed cluster to a new image tag one
// component at a time, in batches, gated by target health.
//
// Batching strategy:
//   - StatefulSet: the pod template image is patched together with
//     updateStrategy.rollingUpdate.partition, then the partition is lowered
//     batch by batch (highest ordinal first). No pod is deleted by the operator.
//   - DaemonSet: one logical batch. The image is patched and the operator waits
//     for the DaemonSet controller to roll every node (fuse is stateless and
//     the chart's maxUnavailable governs disruption).
type UpgradeReconciler struct {
	client.Client
	Scheme  *runtime.Scheme
	Runners RunnerFactory
	Now     func() time.Time
}

// +kubebuilder:rbac:groups=storage.opic.io,resources=threefsupgrades,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=storage.opic.io,resources=threefsupgrades/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=storage.opic.io,resources=threefsclusters,verbs=get;list;watch

// Reconcile implements reconcile.Reconciler.
func (r *UpgradeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	var upgrade storagev1alpha1.ThreeFSUpgrade
	if err := r.Get(ctx, req.NamespacedName, &upgrade); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !upgrade.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	switch upgrade.Status.Phase {
	case storagev1alpha1.UpgradePhaseSucceeded, storagev1alpha1.UpgradePhaseFailed:
		return ctrl.Result{}, nil
	}

	var cluster storagev1alpha1.ThreeFSCluster
	key := types.NamespacedName{Namespace: upgrade.Namespace, Name: upgrade.Spec.ClusterRef.Name}
	if err := r.Get(ctx, key, &cluster); err != nil {
		if client.IgnoreNotFound(err) == nil {
			return r.fail(ctx, &upgrade, fmt.Errorf("clusterRef %q not found in namespace %q", upgrade.Spec.ClusterRef.Name, upgrade.Namespace))
		}
		return ctrl.Result{}, err
	}

	if upgrade.Status.Components == nil {
		upgrade.Status.Components = map[string]storagev1alpha1.ComponentUpgradeStatus{}
	}
	now := metav1.Now()
	if upgrade.Status.StartedAt == nil {
		upgrade.Status.StartedAt = &now
	}
	if upgrade.Status.Phase == "" {
		upgrade.Status.Phase = storagev1alpha1.UpgradePhasePending
	}

	batchSize := upgrade.Spec.EffectiveBatchSize(cluster.Spec)
	pause := secondsOrDefault(upgrade.Spec.EffectivePauseSeconds(cluster.Spec), 30)

	order := plan.DesiredOrder(upgrade.Spec.ComponentOrder)
	for _, name := range order {
		if _, ok := cluster.Spec.ComponentByName(name); !ok {
			return r.fail(ctx, &upgrade, fmt.Errorf("component %q is not listed in ThreeFSCluster %q spec.components", name, cluster.Name))
		}
	}

	// Health gate: only before the roll starts. While a component is rolling the
	// cluster is expected to be in flux (mgmtd election, target sync).
	if r.Runners == nil {
		return r.fail(ctx, &upgrade, fmt.Errorf("no runner factory configured"))
	}
	if upgrade.Status.Phase == storagev1alpha1.UpgradePhasePending && cluster.Spec.UpgradePolicy.RequireHealthyTargets {
		result, proceed, err := r.healthGate(ctx, &upgrade, &cluster)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !proceed {
			return result, nil
		}
	}

	for _, name := range order {
		comp, _ := cluster.Spec.ComponentByName(name)
		result, done, err := r.reconcileComponent(ctx, &upgrade, &cluster, comp, batchSize, pause)
		if err != nil {
			log.Error(err, "component roll failed", "component", name)
			return r.fail(ctx, &upgrade, err)
		}
		if !done {
			return result, nil
		}
	}

	// Every component is on the target tag: verify data-plane health.
	upgrade.Status.Phase = storagev1alpha1.UpgradePhaseVerifying
	upgrade.Status.CurrentComponent = ""
	upgrade.Status.CurrentBatch = 0
	unhealthy, err := r.countUnhealthyTargets(ctx, &cluster)
	if err != nil {
		upgrade.Status.Message = "verification probe failed: " + err.Error()
		setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionProgressing,
			metav1.ConditionFalse, "VerifyPending", upgrade.Status.Message)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.updateStatus(ctx, &upgrade)
	}
	if unhealthy > 0 {
		upgrade.Status.Message = fmt.Sprintf("%d targets are not UPTODATE; waiting before declaring success", unhealthy)
		setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionProgressing,
			metav1.ConditionFalse, "VerifyPending", upgrade.Status.Message)
		return ctrl.Result{RequeueAfter: 30 * time.Second}, r.updateStatus(ctx, &upgrade)
	}

	finished := metav1.Now()
	upgrade.Status.Phase = storagev1alpha1.UpgradePhaseSucceeded
	upgrade.Status.CompletionTime = &finished
	upgrade.Status.Message = fmt.Sprintf("all components run %s and every target is healthy", upgrade.Spec.ImageTag)
	upgrade.Status.NextRequeueSeconds = 0
	setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionProgressing,
		metav1.ConditionFalse, "UpgradeComplete", upgrade.Status.Message)
	setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionComplete,
		metav1.ConditionTrue, "UpgradeComplete", upgrade.Status.Message)
	return ctrl.Result{}, r.updateStatus(ctx, &upgrade)
}

// healthGate blocks the roll while targets are unhealthy or the cluster cannot
// be probed.
func (r *UpgradeReconciler) healthGate(ctx context.Context, upgrade *storagev1alpha1.ThreeFSUpgrade, cluster *storagev1alpha1.ThreeFSCluster) (ctrl.Result, bool, error) {
	runner, err := r.Runners.RunnerFor(ctx, cluster)
	if err == nil {
		var out string
		out, err = runner.Run(ctx, admincli.ListTargets()...)
		if err == nil {
			var targets []admincli.Target
			targets, err = admincli.ParseTargets(out)
			if err == nil {
				if bad := plan.UnhealthyTargets(targets); len(bad) > 0 {
					upgrade.Status.Phase = storagev1alpha1.UpgradePhasePending
					upgrade.Status.Message = fmt.Sprintf("%d/%d targets are not SERVING+UPTODATE; refusing to start", len(bad), len(targets))
					setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionBlocked,
						metav1.ConditionTrue, "UnhealthyTargets", upgrade.Status.Message)
					return ctrl.Result{RequeueAfter: 30 * time.Second}, false, r.updateStatus(ctx, upgrade)
				}
				setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionBlocked,
					metav1.ConditionFalse, "ClusterHealthy", "all targets are SERVING+UPTODATE")
				return ctrl.Result{}, true, nil
			}
		}
	}
	upgrade.Status.Phase = storagev1alpha1.UpgradePhasePending
	upgrade.Status.Message = "cluster probe failed: " + err.Error()
	setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionBlocked,
		metav1.ConditionTrue, "ProbeFailed", upgrade.Status.Message)
	return ctrl.Result{RequeueAfter: 30 * time.Second}, false, r.updateStatus(ctx, upgrade)
}

// reconcileComponent advances one component. done=true means it is fully on the
// target tag and the caller may move on to the next component.
func (r *UpgradeReconciler) reconcileComponent(
	ctx context.Context,
	upgrade *storagev1alpha1.ThreeFSUpgrade,
	cluster *storagev1alpha1.ThreeFSCluster,
	comp storagev1alpha1.ComponentRef,
	batchSize int32,
	pause time.Duration,
) (ctrl.Result, bool, error) {
	if len(comp.Selector) == 0 {
		return ctrl.Result{}, false, fmt.Errorf("component %s: spec.components[].selector is required", comp.Name)
	}
	image := imageFor(cluster.Spec.ImagePrefix, comp.Name, upgrade.Spec.ImageTag)
	container := containerName(comp)

	pods, err := r.listPods(ctx, cluster.Namespace, comp.Selector)
	if err != nil {
		return ctrl.Result{}, false, err
	}
	if len(pods) == 0 {
		return ctrl.Result{}, false, fmt.Errorf("component %s: no pods match selector %v", comp.Name, comp.Selector)
	}

	st, seen := upgrade.Status.Components[comp.Name]
	if !seen || len(st.Batches) == 0 {
		st, err = newComponentStatus(pods, comp, upgrade.Spec.ImageTag, batchSize)
		if err != nil {
			return ctrl.Result{}, false, err
		}
		upgrade.Status.Components[comp.Name] = st
	}

	if allPodsOnImage(pods, container, image) {
		st.State = "Done"
		st.UpdatedPods = st.TotalPods
		finished := metav1.Now()
		for i := range st.Batches {
			if st.Batches[i].CompletedAt == nil {
				st.Batches[i].CompletedAt = &finished
			}
			st.Batches[i].Done = true
		}
		if st.CompletedAt == nil {
			st.CompletedAt = &finished
		}
		upgrade.Status.Components[comp.Name] = st
		upgrade.Status.CompletedComponents = appendUnique(upgrade.Status.CompletedComponents, comp.Name)
		if upgrade.Status.Phase == storagev1alpha1.UpgradePhasePending {
			upgrade.Status.Phase = storagev1alpha1.UpgradePhaseRolling
		}
		setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionProgressing,
			metav1.ConditionTrue, "ComponentUpToDate", fmt.Sprintf("%s already runs %s", comp.Name, upgrade.Spec.ImageTag))
		return ctrl.Result{}, true, nil
	}

	idx := -1
	for i := range st.Batches {
		if !st.Batches[i].Done {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ctrl.Result{}, false, fmt.Errorf("component %s: every batch is marked done but pods are not all on %s (pods changed during the roll?)", comp.Name, image)
	}

	upgrade.Status.Phase = storagev1alpha1.UpgradePhaseRolling
	upgrade.Status.CurrentComponent = comp.Name
	upgrade.Status.CurrentBatch = int32(idx)
	upgrade.Status.Components[comp.Name] = st
	setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionProgressing,
		metav1.ConditionTrue, "RollingBatch",
		fmt.Sprintf("%s batch %d/%d (%s)", comp.Name, idx+1, len(st.Batches), upgrade.Spec.ImageTag))

	switch comp.Kind {
	case "StatefulSet":
		return r.rollStatefulSetBatch(ctx, upgrade, cluster, comp, container, image, batchSize, pause, idx)
	case "DaemonSet":
		return r.rollDaemonSet(ctx, upgrade, cluster, comp, container, image, pause, idx)
	default:
		return ctrl.Result{}, false, fmt.Errorf("component %s: unsupported kind %q", comp.Name, comp.Kind)
	}
}

func (r *UpgradeReconciler) rollStatefulSetBatch(
	ctx context.Context,
	upgrade *storagev1alpha1.ThreeFSUpgrade,
	cluster *storagev1alpha1.ThreeFSCluster,
	comp storagev1alpha1.ComponentRef,
	container, image string,
	batchSize int32,
	pause time.Duration,
	idx int,
) (ctrl.Result, bool, error) {
	sts, err := r.getStatefulSet(ctx, cluster.Namespace, comp.Selector)
	if err != nil {
		return ctrl.Result{}, false, err
	}
	st := upgrade.Status.Components[comp.Name]
	partition := plan.PartitionForBatch(st.TotalPods, batchSize, int32(idx))

	needsUpdate := false
	if specImage(sts.Spec.Template.Spec, container) != image {
		setPodImage(&sts.Spec.Template.Spec, container, image)
		needsUpdate = true
	}
	if sts.Spec.UpdateStrategy.Type != appsv1.RollingUpdateStatefulSetStrategyType {
		sts.Spec.UpdateStrategy.Type = appsv1.RollingUpdateStatefulSetStrategyType
		needsUpdate = true
	}
	if sts.Spec.UpdateStrategy.RollingUpdate == nil {
		sts.Spec.UpdateStrategy.RollingUpdate = &appsv1.RollingUpdateStatefulSetStrategy{}
		needsUpdate = true
	}
	if sts.Spec.UpdateStrategy.RollingUpdate.Partition == nil || *sts.Spec.UpdateStrategy.RollingUpdate.Partition != partition {
		sts.Spec.UpdateStrategy.RollingUpdate.Partition = ptr.To(partition)
		needsUpdate = true
	}
	if needsUpdate {
		if err := r.Update(ctx, sts); err != nil {
			return ctrl.Result{}, false, fmt.Errorf("patch statefulset %s: %w", sts.Name, err)
		}
		if st.Batches[idx].StartedAt == nil {
			started := metav1.Now()
			st.Batches[idx].StartedAt = &started
		}
		st.State = "Rolling"
		upgrade.Status.Components[comp.Name] = st
		upgrade.Status.Message = fmt.Sprintf("%s: patched %s to partition %d", comp.Name, sts.Name, partition)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, false, r.updateStatus(ctx, upgrade)
	}

	pods, err := r.listPods(ctx, cluster.Namespace, comp.Selector)
	if err != nil {
		return ctrl.Result{}, false, err
	}
	byName := make(map[string]*corev1.Pod, len(pods))
	for i := range pods {
		byName[pods[i].Name] = &pods[i]
	}
	if !batchPodsUpdated(byName, st.Batches[idx].Pods, container, image) {
		return ctrl.Result{RequeueAfter: 10 * time.Second}, false, r.updateStatus(ctx, upgrade)
	}

	finished := metav1.Now()
	st.Batches[idx].Done = true
	st.Batches[idx].CompletedAt = &finished
	if st.Batches[idx].StartedAt == nil {
		st.Batches[idx].StartedAt = &finished
	}
	st.UpdatedPods = int32(countBatchPods(st.Batches, idx))
	upgrade.Status.Components[comp.Name] = st
	upgrade.Status.Message = fmt.Sprintf("%s: batch %d/%d complete", comp.Name, idx+1, len(st.Batches))

	if idx+1 >= len(st.Batches) {
		// Last batch applied; the next reconcile sees all pods updated and
		// marks the component Done.
		return ctrl.Result{RequeueAfter: 5 * time.Second}, false, r.updateStatus(ctx, upgrade)
	}
	return ctrl.Result{RequeueAfter: pause}, false, r.updateStatus(ctx, upgrade)
}

func (r *UpgradeReconciler) rollDaemonSet(
	ctx context.Context,
	upgrade *storagev1alpha1.ThreeFSUpgrade,
	cluster *storagev1alpha1.ThreeFSCluster,
	comp storagev1alpha1.ComponentRef,
	container, image string,
	pause time.Duration,
	idx int,
) (ctrl.Result, bool, error) {
	ds, err := r.getDaemonSet(ctx, cluster.Namespace, comp.Selector)
	if err != nil {
		return ctrl.Result{}, false, err
	}
	st := upgrade.Status.Components[comp.Name]
	if specImage(ds.Spec.Template.Spec, container) != image {
		setPodImage(&ds.Spec.Template.Spec, container, image)
		if err := r.Update(ctx, ds); err != nil {
			return ctrl.Result{}, false, fmt.Errorf("patch daemonset %s: %w", ds.Name, err)
		}
		if st.Batches[idx].StartedAt == nil {
			started := metav1.Now()
			st.Batches[idx].StartedAt = &started
		}
		st.State = "Rolling"
		upgrade.Status.Components[comp.Name] = st
		upgrade.Status.Message = fmt.Sprintf("%s: patched %s to %s", comp.Name, ds.Name, upgrade.Spec.ImageTag)
		return ctrl.Result{RequeueAfter: 10 * time.Second}, false, r.updateStatus(ctx, upgrade)
	}
	// DaemonSet rollout is driven by maxUnavailable; wait for it to converge.
	upgrade.Status.Message = fmt.Sprintf("%s: waiting for daemonset %s rollout", comp.Name, ds.Name)
	return ctrl.Result{RequeueAfter: pause}, false, r.updateStatus(ctx, upgrade)
}

func (r *UpgradeReconciler) listPods(ctx context.Context, namespace string, selector map[string]string) ([]corev1.Pod, error) {
	var list corev1.PodList
	if err := r.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabels(selector)); err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].Name < list.Items[j].Name })
	return list.Items, nil
}

func (r *UpgradeReconciler) getStatefulSet(ctx context.Context, namespace string, selector map[string]string) (*appsv1.StatefulSet, error) {
	var list appsv1.StatefulSetList
	if err := r.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabels(selector)); err != nil {
		return nil, fmt.Errorf("list statefulsets: %w", err)
	}
	if len(list.Items) != 1 {
		return nil, fmt.Errorf("selector %v matched %d statefulsets, want exactly 1", selector, len(list.Items))
	}
	return &list.Items[0], nil
}

func (r *UpgradeReconciler) getDaemonSet(ctx context.Context, namespace string, selector map[string]string) (*appsv1.DaemonSet, error) {
	var list appsv1.DaemonSetList
	if err := r.List(ctx, &list, client.InNamespace(namespace), client.MatchingLabels(selector)); err != nil {
		return nil, fmt.Errorf("list daemonsets: %w", err)
	}
	if len(list.Items) != 1 {
		return nil, fmt.Errorf("selector %v matched %d daemonsets, want exactly 1", selector, len(list.Items))
	}
	return &list.Items[0], nil
}

func (r *UpgradeReconciler) countUnhealthyTargets(ctx context.Context, cluster *storagev1alpha1.ThreeFSCluster) (int, error) {
	if r.Runners == nil {
		return 0, fmt.Errorf("no runner factory configured")
	}
	runner, err := r.Runners.RunnerFor(ctx, cluster)
	if err != nil {
		return 0, err
	}
	out, err := runner.Run(ctx, admincli.ListTargets()...)
	if err != nil {
		return 0, err
	}
	targets, err := admincli.ParseTargets(out)
	if err != nil {
		return 0, err
	}
	return len(plan.UnhealthyTargets(targets)), nil
}

func (r *UpgradeReconciler) updateStatus(ctx context.Context, upgrade *storagev1alpha1.ThreeFSUpgrade) error {
	upgrade.Status.ObservedGeneration = upgrade.Generation
	return r.Status().Update(ctx, upgrade)
}

func (r *UpgradeReconciler) fail(ctx context.Context, upgrade *storagev1alpha1.ThreeFSUpgrade, cause error) (ctrl.Result, error) {
	now := metav1.Now()
	upgrade.Status.Phase = storagev1alpha1.UpgradePhaseFailed
	upgrade.Status.Message = cause.Error()
	if upgrade.Status.CompletionTime == nil {
		upgrade.Status.CompletionTime = &now
	}
	setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionProgressing,
		metav1.ConditionFalse, "UpgradeFailed", cause.Error())
	setCondition(&upgrade.Status.Conditions, upgrade.Generation, conditionComplete,
		metav1.ConditionFalse, "UpgradeFailed", cause.Error())
	return ctrl.Result{}, r.updateStatus(ctx, upgrade)
}

// newComponentStatus snapshots the pre-roll state and slices the pods.
func newComponentStatus(pods []corev1.Pod, comp storagev1alpha1.ComponentRef, tag string, batchSize int32) (storagev1alpha1.ComponentUpgradeStatus, error) {
	names := make([]string, 0, len(pods))
	for i := range pods {
		names = append(names, pods[i].Name)
	}
	var batches [][]string
	var err error
	switch comp.Kind {
	case "StatefulSet":
		batches, err = plan.BatchStatefulSetPods(names, batchSize)
	case "DaemonSet":
		batches = [][]string{names}
	default:
		return storagev1alpha1.ComponentUpgradeStatus{}, fmt.Errorf("component %s: unsupported kind %q", comp.Name, comp.Kind)
	}
	if err != nil {
		return storagev1alpha1.ComponentUpgradeStatus{}, fmt.Errorf("component %s: %w", comp.Name, err)
	}

	st := storagev1alpha1.ComponentUpgradeStatus{
		State:       "Rolling",
		TargetTag:   tag,
		FromVersion: imageTag(podImage(&pods[0], containerName(comp))),
		TotalPods:   int32(len(names)),
	}
	for i, batch := range batches {
		st.Batches = append(st.Batches, storagev1alpha1.BatchStatus{Index: int32(i), Pods: batch})
	}
	return st, nil
}

func appendUnique(list []string, value string) []string {
	for _, v := range list {
		if v == value {
			return list
		}
	}
	return append(list, value)
}

// setPodImage rewrites the named container image and reports nothing: callers
// compare before/after with podImage.
func setPodImage(spec *corev1.PodSpec, container, image string) {
	for i := range spec.Containers {
		if spec.Containers[i].Name == container {
			spec.Containers[i].Image = image
			return
		}
	}
}

func batchPodsUpdated(byName map[string]*corev1.Pod, names []string, container, image string) bool {
	for _, name := range names {
		pod, ok := byName[name]
		if !ok {
			return false
		}
		if podImage(pod, container) != image || !podReady(pod) {
			return false
		}
	}
	return len(names) > 0
}

func countBatchPods(batches []storagev1alpha1.BatchStatus, upto int) int {
	n := 0
	for i := 0; i <= upto && i < len(batches); i++ {
		n += len(batches[i].Pods)
	}
	return n
}

// imageTag extracts the tag from an image reference.
func imageTag(image string) string {
	idx := strings.LastIndex(image, ":")
	if idx < 0 || idx < strings.LastIndex(image, "/") {
		return ""
	}
	return image[idx+1:]
}

// SetupWithManager registers the controller.
func (r *UpgradeReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&storagev1alpha1.ThreeFSUpgrade{}).
		Named("threefsupgrade").
		Complete(r)
}
