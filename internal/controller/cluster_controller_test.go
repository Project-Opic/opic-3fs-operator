package controller

import (
	"context"
	"fmt"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
)

func newCluster(name string) *storagev1alpha1.ThreeFSCluster {
	return &storagev1alpha1.ThreeFSCluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "3fs", Generation: 1},
		Spec: storagev1alpha1.ThreeFSClusterSpec{
			ClusterID:   "containerized",
			ImagePrefix: "registry.example.com/opic",
			Components: []storagev1alpha1.ComponentRef{
				{Name: "mgmtd", Kind: "StatefulSet", Selector: map[string]string{"app.kubernetes.io/component": "mgmtd"}},
			},
			ProbeIntervalSeconds: 30,
		},
	}
}

func TestClusterReconcileReady(t *testing.T) {
	nodes := []admincli.Node{
		{ID: 2, Type: "MGMTD", State: "PRIMARY_MGMTD", Hostname: "mgmtd-3fs-2", Version: "250228-dev-1-999999-487d710d"},
		{ID: 100, Type: "META", State: "HEARTBEAT_CONNECTED", Hostname: "meta-3fs-100", Version: "250228-dev-1-999999-487d710d"},
		{ID: 10000, Type: "STORAGE", State: "HEARTBEAT_CONNECTED", Hostname: "storage-3fs-1", Version: "250228-dev-1-999999-487d710d"},
	}
	targets := []admincli.Target{
		servingTarget(101000000111, 900100016, 10000),
		servingTarget(101000100111, 900100016, 10001),
	}
	chains := []admincli.Chain{{ID: 900100016, ReferencedBy: 1, Version: 8, Status: "SERVING"}}
	runner := &fakeRunner{runFn: func(args []string) (string, error) {
		switch args[0] {
		case "list-nodes":
			return renderNodes(nodes), nil
		case "list-targets":
			return renderTargets(targets), nil
		case "list-chains":
			return renderChains(chains), nil
		}
		return "", fmt.Errorf("unexpected command %v", args)
	}}

	cluster := newCluster("3fs")
	c := newFakeClient(t).WithStatusSubresource(&storagev1alpha1.ThreeFSCluster{}).WithObjects(cluster).Build()
	r := &ClusterReconciler{Client: c, Runners: fakeFactory{runner: runner}}

	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "3fs", Name: "3fs"}})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if res.RequeueAfter.Seconds() != 30 {
		t.Fatalf("requeue after = %v, want 30s", res.RequeueAfter)
	}

	var got storagev1alpha1.ThreeFSCluster
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(cluster), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != storagev1alpha1.ClusterPhaseReady {
		t.Fatalf("phase = %q (%v)", got.Status.Phase, got.Status.Conditions)
	}
	if got.Status.Version != "250228-dev-1-999999-487d710d" {
		t.Fatalf("version = %q", got.Status.Version)
	}
	if got.Status.Targets.Total != 2 || got.Status.Targets.Uptodate != 2 || got.Status.Targets.Chains != 1 {
		t.Fatalf("targets = %+v", got.Status.Targets)
	}
	if len(got.Status.Nodes) != 3 || got.Status.Nodes[0].ID != 2 {
		t.Fatalf("nodes = %+v", got.Status.Nodes)
	}
	if got.Status.LastProbeTime == nil {
		t.Fatal("lastProbeTime not set")
	}
}

func TestClusterReconcileDegradedAndError(t *testing.T) {
	cluster := newCluster("3fs")

	unhealthy := []admincli.Target{
		servingTarget(101000000111, 900100016, 10000),
		func() admincli.Target {
			tg := servingTarget(101000100111, 900100016, 10001)
			tg.LocalState = "SYNCING"
			return tg
		}(),
	}
	runner := &fakeRunner{runFn: func(args []string) (string, error) {
		switch args[0] {
		case "list-nodes":
			return renderNodes([]admincli.Node{{ID: 1, Type: "MGMTD", State: "HEARTBEAT_CONNECTED", Hostname: "m", Version: "v"}}), nil
		case "list-targets":
			return renderTargets(unhealthy), nil
		case "list-chains":
			return renderChains([]admincli.Chain{{ID: 900100016, Status: "SERVING"}}), nil
		}
		return "", fmt.Errorf("unexpected %v", args)
	}}

	c := newFakeClient(t).WithStatusSubresource(&storagev1alpha1.ThreeFSCluster{}).WithObjects(cluster).Build()
	r := &ClusterReconciler{Client: c, Runners: fakeFactory{runner: runner}}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cluster)}); err != nil {
		t.Fatal(err)
	}
	var got storagev1alpha1.ThreeFSCluster
	_ = c.Get(context.Background(), client.ObjectKeyFromObject(cluster), &got)
	if got.Status.Phase != storagev1alpha1.ClusterPhaseDegraded {
		t.Fatalf("phase = %q, want Degraded", got.Status.Phase)
	}

	// Probe failure is recorded, not returned: the operator should not hot-loop
	// on a missing admin-cli pod.
	badRunner := &fakeRunner{runFn: func(args []string) (string, error) {
		return "", fmt.Errorf("pod not found")
	}}
	r2 := &ClusterReconciler{Client: c, Runners: fakeFactory{runner: badRunner}}
	res, err := r2.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cluster)})
	if err != nil {
		t.Fatalf("probe failure must not return an error: %v", err)
	}
	if res.RequeueAfter.Seconds() != 30 {
		t.Fatalf("requeue after = %v", res.RequeueAfter)
	}
	_ = c.Get(context.Background(), client.ObjectKeyFromObject(cluster), &got)
	if got.Status.Phase != storagev1alpha1.ClusterPhaseError {
		t.Fatalf("phase = %q, want Error", got.Status.Phase)
	}
}

func TestClusterReconcileNotFound(t *testing.T) {
	c := newFakeClient(t).Build()
	r := &ClusterReconciler{Client: c}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "3fs", Name: "nope"}}); err != nil {
		t.Fatalf("not found must be ignored: %v", err)
	}
}
