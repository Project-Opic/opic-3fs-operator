package controller

import (
	"context"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
	"github.com/Project-Opic/opic-3fs-operator/internal/plan"
)

const (
	testPrefix = "registry.example.com/opic"
	testOldTag = "oe-487d710"
	testNewTag = "oe-aaaaaaa"
)

func metaLabels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "3fs",
		"app.kubernetes.io/instance":  "3fs",
		"app.kubernetes.io/component": "meta",
	}
}

func metaPod(ordinal int) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("meta-3fs-%d", ordinal),
			Namespace: "3fs",
			Labels:    metaLabels(),
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name:  "meta",
			Image: testPrefix + "/3fs-meta:" + testOldTag,
		}}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		},
	}
}

func metaStatefulSet() *appsv1.StatefulSet {
	return &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "meta-3fs", Namespace: "3fs", Labels: metaLabels()},
		Spec: appsv1.StatefulSetSpec{
			Replicas: ptr.To(int32(3)),
			Selector: &metav1.LabelSelector{MatchLabels: metaLabels()},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: metaLabels()},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name:  "meta",
					Image: testPrefix + "/3fs-meta:" + testOldTag,
				}}},
			},
		},
	}
}

func upgradeFixture() (*storagev1alpha1.ThreeFSCluster, *storagev1alpha1.ThreeFSUpgrade) {
	cluster := newCluster("3fs")
	cluster.Spec.Components = []storagev1alpha1.ComponentRef{{
		Name: "meta", Kind: "StatefulSet",
		Selector: map[string]string{"app.kubernetes.io/component": "meta"},
	}}
	cluster.Spec.UpgradePolicy.RequireHealthyTargets = true
	upgrade := &storagev1alpha1.ThreeFSUpgrade{
		ObjectMeta: metav1.ObjectMeta{Name: "roll-1", Namespace: "3fs", Generation: 1},
		Spec: storagev1alpha1.ThreeFSUpgradeSpec{
			ClusterRef:     corev1.LocalObjectReference{Name: "3fs"},
			ImageTag:       testNewTag,
			BatchSize:      1,
			ComponentOrder: []string{"meta"},
		},
	}
	return cluster, upgrade
}

func healthyTargetsRunner() *fakeRunner {
	targets := renderTargets([]admincli.Target{
		servingTarget(101000000111, 900100016, 10000),
		servingTarget(101000100111, 900100016, 10001),
	})
	return &fakeRunner{runFn: func(args []string) (string, error) {
		switch args[0] {
		case "list-targets":
			return targets, nil
		case "list-nodes":
			return renderNodes([]admincli.Node{{ID: 1, Type: "META", State: "HEARTBEAT_CONNECTED", Hostname: "meta", Version: "v"}}), nil
		}
		return "", fmt.Errorf("unexpected %v", args)
	}}
}

// TestUpgradeRollsInPartitionBatches drives the reconciler and plays the part
// of the StatefulSet controller: pods at ordinals >= partition adopt the new
// image. It asserts the operator never rolls everything at once.
func TestUpgradeRollsInPartitionBatches(t *testing.T) {
	cluster, upgrade := upgradeFixture()
	objects := []client.Object{cluster, upgrade, metaStatefulSet(), metaPod(0), metaPod(1), metaPod(2)}
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSUpgrade{}, &storagev1alpha1.ThreeFSCluster{}).
		WithObjects(objects...).
		Build()
	r := &UpgradeReconciler{Client: c, Runners: fakeFactory{runner: healthyTargetsRunner()}}

	key := types.NamespacedName{Namespace: "3fs", Name: "roll-1"}
	seenPartitions := map[int32]bool{}
	for i := 0; i < 20; i++ {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatalf("reconcile %d: %v", i, err)
		}
		var sts appsv1.StatefulSet
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: "3fs", Name: "meta-3fs"}, &sts); err != nil {
			t.Fatal(err)
		}
		if sts.Spec.UpdateStrategy.RollingUpdate != nil && sts.Spec.UpdateStrategy.RollingUpdate.Partition != nil {
			seenPartitions[*sts.Spec.UpdateStrategy.RollingUpdate.Partition] = true
		}
		// Simulate the StatefulSet controller updating eligible pods.
		partition := int32(0)
		if sts.Spec.UpdateStrategy.RollingUpdate != nil && sts.Spec.UpdateStrategy.RollingUpdate.Partition != nil {
			partition = *sts.Spec.UpdateStrategy.RollingUpdate.Partition
		}
		var pods corev1.PodList
		if err := c.List(context.Background(), &pods, client.InNamespace("3fs")); err != nil {
			t.Fatal(err)
		}
		for j := range pods.Items {
			pod := pods.Items[j]
			ord, ok := plan.PodOrdinal(pod.Name)
			if !ok || ord < partition {
				continue
			}
			pod.Spec.Containers[0].Image = testPrefix + "/3fs-meta:" + testNewTag
			if err := c.Update(context.Background(), &pod); err != nil {
				t.Fatal(err)
			}
		}

		var got storagev1alpha1.ThreeFSUpgrade
		if err := c.Get(context.Background(), key, &got); err != nil {
			t.Fatal(err)
		}
		if got.Status.Phase == storagev1alpha1.UpgradePhaseSucceeded {
			break
		}
	}

	var got storagev1alpha1.ThreeFSUpgrade
	if err := c.Get(context.Background(), key, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != storagev1alpha1.UpgradePhaseSucceeded {
		t.Fatalf("phase = %q message=%q", got.Status.Phase, got.Status.Message)
	}
	meta := got.Status.Components["meta"]
	if meta.State != "Done" || meta.TotalPods != 3 || len(meta.Batches) != 3 {
		t.Fatalf("component status = %+v", meta)
	}
	for i, b := range meta.Batches {
		if !b.Done || len(b.Pods) != 1 {
			t.Fatalf("batch = %+v", b)
		}
		if b.Index != int32(i) {
			t.Fatalf("batch %d has index %d", i, b.Index)
		}
	}
	if meta.Batches[0].Pods[0] != "meta-3fs-2" {
		t.Fatalf("first batch should be the highest ordinal, got %v", meta.Batches[0].Pods)
	}
	// partition 2 → only ordinal 2 eligible; 1 → ordinals 1,2; 0 → all.
	for _, want := range []int32{2, 1, 0} {
		if !seenPartitions[want] {
			t.Fatalf("partition %d never observed; saw %v", want, seenPartitions)
		}
	}
	if meta.FromVersion != testOldTag {
		t.Fatalf("fromVersion = %q", meta.FromVersion)
	}
}

func TestUpgradeBlockedByUnhealthyTargets(t *testing.T) {
	cluster, upgrade := upgradeFixture()
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSUpgrade{}, &storagev1alpha1.ThreeFSCluster{}).
		WithObjects(cluster, upgrade, metaStatefulSet(), metaPod(0), metaPod(1), metaPod(2)).
		Build()

	bad := servingTarget(101000000111, 900100016, 10000)
	bad.LocalState = "SYNCING"
	runner := &fakeRunner{runFn: func(args []string) (string, error) {
		if args[0] == "list-targets" {
			return renderTargets([]admincli.Target{bad, servingTarget(101000100111, 900100016, 10001)}), nil
		}
		return "", fmt.Errorf("unexpected %v", args)
	}}
	r := &UpgradeReconciler{Client: c, Runners: fakeFactory{runner: runner}}

	key := types.NamespacedName{Namespace: "3fs", Name: "roll-1"}
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
	if err != nil {
		t.Fatal(err)
	}
	if res.RequeueAfter == 0 {
		t.Fatal("blocked upgrade must requeue")
	}
	var got storagev1alpha1.ThreeFSUpgrade
	_ = c.Get(context.Background(), key, &got)
	if got.Status.Phase != storagev1alpha1.UpgradePhasePending {
		t.Fatalf("phase = %q, want Pending", got.Status.Phase)
	}
	if runner.has("offline-target") {
		t.Fatal("no admin_cli mutation should have run")
	}
}

func TestUpgradeFailsOnUnknownComponent(t *testing.T) {
	cluster, upgrade := upgradeFixture()
	upgrade.Spec.ComponentOrder = []string{"mgmtd"}
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSUpgrade{}, &storagev1alpha1.ThreeFSCluster{}).
		WithObjects(cluster, upgrade).
		Build()
	r := &UpgradeReconciler{Client: c, Runners: fakeFactory{runner: healthyTargetsRunner()}}

	key := types.NamespacedName{Namespace: "3fs", Name: "roll-1"}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}
	var got storagev1alpha1.ThreeFSUpgrade
	_ = c.Get(context.Background(), key, &got)
	if got.Status.Phase != storagev1alpha1.UpgradePhaseFailed {
		t.Fatalf("phase = %q, want Failed", got.Status.Phase)
	}
}

func TestUpgradeTerminalNoop(t *testing.T) {
	_, upgrade := upgradeFixture()
	upgrade.Status.Phase = storagev1alpha1.UpgradePhaseSucceeded
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSUpgrade{}).
		WithObjects(upgrade).
		Build()
	r := &UpgradeReconciler{Client: c}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "3fs", Name: "roll-1"}}); err != nil {
		t.Fatal(err)
	}
}
