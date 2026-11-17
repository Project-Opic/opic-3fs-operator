package controller

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
)

func argValue(args []string, flag string) string {
	prefix := flag + "="
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix)
		}
	}
	return ""
}

func replacementFixture() (*storagev1alpha1.ThreeFSCluster, *storagev1alpha1.ThreeFSStorageReplacement) {
	cluster := newCluster("3fs")
	cluster.Spec.Components = []storagev1alpha1.ComponentRef{{
		Name: "storage", Kind: "StatefulSet",
		Selector: map[string]string{"app.kubernetes.io/component": "storage"},
	}}
	repl := &storagev1alpha1.ThreeFSStorageReplacement{
		ObjectMeta: metav1.ObjectMeta{Name: "replace-1", Namespace: "3fs", Generation: 1},
		Spec: storagev1alpha1.ThreeFSStorageReplacementSpec{
			ClusterRef:   corev1.LocalObjectReference{Name: "3fs"},
			OldNodeID:    10000,
			OldNodeType:  "STORAGE",
			NewNodeID:    10002,
			PauseSeconds: 1,
		},
	}
	return cluster, repl
}

// clusterState is a tiny mutable model of the admin_cli view.
type clusterState struct {
	nodes    []admincli.Node
	targets  []admincli.Target
	chains   []admincli.Chain
	commands [][]string
	uploads  []string
}

func newClusterState() *clusterState {
	return &clusterState{
		nodes: []admincli.Node{
			{ID: 1, Type: "MGMTD", State: "PRIMARY_MGMTD", Hostname: "mgmtd-3fs-1", Version: "v1"},
			{ID: 10001, Type: "STORAGE", State: "HEARTBEAT_CONNECTED", Hostname: "storage-3fs-2", Version: "v1"},
			{ID: 10000, Type: "STORAGE", State: "HEARTBEAT_CONNECTED", Hostname: "storage-3fs-1", Version: "v1"},
			{ID: 10002, Type: "STORAGE", State: "HEARTBEAT_CONNECTED", Hostname: "storage-3fs-4", Version: "v1"},
		},
		targets: []admincli.Target{
			servingTarget(101000000111, 900100016, 10000),
			servingTarget(101000100111, 900100016, 10001),
			servingTarget(101000000112, 900100017, 10000),
			servingTarget(101000100112, 900100017, 10001),
		},
		chains: []admincli.Chain{
			{ID: 900100016, ReferencedBy: 1, Version: 8, Status: "SERVING"},
			{ID: 900100017, ReferencedBy: 1, Version: 8, Status: "SERVING"},
		},
	}
}

func (s *clusterState) runner() *fakeRunner {
	r := &fakeRunner{}
	r.runFn = func(args []string) (string, error) {
		s.commands = append(s.commands, args)
		switch args[0] {
		case "list-nodes":
			return renderNodes(s.nodes), nil
		case "list-targets":
			return renderTargets(s.targets), nil
		case "list-chains":
			return renderChains(s.chains), nil
		case "create-target":
			id, _ := strconv.ParseUint(argValue(args, "--target-id"), 10, 64)
			chain, _ := strconv.ParseUint(argValue(args, "--chain-id"), 10, 64)
			node, _ := strconv.ParseUint(argValue(args, "--node-id"), 10, 32)
			s.targets = append(s.targets, servingTarget(id, chain, uint32(node)))
		case "offline-target":
			id, _ := strconv.ParseUint(argValue(args, "--target-id"), 10, 64)
			for i := range s.targets {
				if s.targets[i].ID == id {
					s.targets[i].PublicState = "OFFLINE"
				}
			}
		case "remove-target":
			id, _ := strconv.ParseUint(argValue(args, "--target-id"), 10, 64)
			kept := s.targets[:0]
			for _, t := range s.targets {
				if t.ID != id {
					kept = append(kept, t)
				}
			}
			s.targets = kept
		case "unregister-node":
			// Recorded via commands; no state needed.
		case "upload-chains":
			s.uploads = append(s.uploads, args[1])
		default:
			return "", fmt.Errorf("unexpected command %v", args)
		}
		return "", nil
	}
	r.execFn = func(argv []string, stdin []byte) (string, error) {
		s.commands = append(s.commands, argv)
		if len(argv) >= 3 && argv[0] == "sh" && strings.Contains(argv[2], "cat > ") {
			s.uploads = append(s.uploads, string(stdin))
			return "", nil
		}
		return "", fmt.Errorf("unexpected exec %v", argv)
	}
	return r
}

func (s *clusterState) count(cmd string) int {
	n := 0
	for _, c := range s.commands {
		if len(c) > 0 && c[0] == cmd {
			n++
		}
	}
	return n
}

func runReplacement(t *testing.T, r *StorageReplacementReconciler, key types.NamespacedName) *storagev1alpha1.ThreeFSStorageReplacement {
	t.Helper()
	for i := 0; i < 20; i++ {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatalf("reconcile %d: %v", i, err)
		}
		var got storagev1alpha1.ThreeFSStorageReplacement
		if err := r.Get(context.Background(), key, &got); err != nil {
			t.Fatal(err)
		}
		switch got.Status.Phase {
		case storagev1alpha1.ReplacementPhaseSucceeded, storagev1alpha1.ReplacementPhaseFailed:
			return &got
		}
	}
	t.Fatalf("replacement did not reach a terminal phase")
	return nil
}

func TestReplacementHappyPath(t *testing.T) {
	cluster, repl := replacementFixture()
	state := newClusterState()
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSStorageReplacement{}, &storagev1alpha1.ThreeFSCluster{}).
		WithObjects(cluster, repl).
		Build()
	r := &StorageReplacementReconciler{Client: c, Runners: fakeFactory{runner: state.runner()}}

	got := runReplacement(t, r, types.NamespacedName{Namespace: "3fs", Name: "replace-1"})
	if got.Status.Phase != storagev1alpha1.ReplacementPhaseSucceeded {
		t.Fatalf("phase = %q message=%q steps=%+v", got.Status.Phase, got.Status.Message, got.Status.Steps)
	}
	if state.count("offline-target") != 2 || state.count("remove-target") != 2 {
		t.Fatalf("offline=%d remove=%d commands=%v", state.count("offline-target"), state.count("remove-target"), state.commands)
	}
	if state.count("unregister-node") != 1 {
		t.Fatalf("unregister-node called %d times", state.count("unregister-node"))
	}
	if len(got.Status.PlannedTargets) != 2 || len(got.Status.PlannedChains) != 2 {
		t.Fatalf("plan = %+v / %+v", got.Status.PlannedTargets, got.Status.PlannedChains)
	}
	if len(got.Status.OfflinedTargets) != 2 || len(got.Status.RemovedTargets) != 2 {
		t.Fatalf("progress = offlined %v removed %v", got.Status.OfflinedTargets, got.Status.RemovedTargets)
	}
	for _, step := range got.Status.Steps {
		if step.State != storagev1alpha1.StepDone && step.State != storagev1alpha1.StepSkipped {
			t.Fatalf("step %s = %s (%s)", step.Name, step.State, step.Detail)
		}
	}
	if got.Status.CompletionTime == nil {
		t.Fatal("completionTime not set")
	}
}

func TestReplacementDryRunExecutesNothing(t *testing.T) {
	cluster, repl := replacementFixture()
	repl.Spec.DryRun = true
	state := newClusterState()
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSStorageReplacement{}, &storagev1alpha1.ThreeFSCluster{}).
		WithObjects(cluster, repl).
		Build()
	r := &StorageReplacementReconciler{Client: c, Runners: fakeFactory{runner: state.runner()}}

	got := runReplacement(t, r, types.NamespacedName{Namespace: "3fs", Name: "replace-1"})
	if got.Status.Phase != storagev1alpha1.ReplacementPhaseSucceeded {
		t.Fatalf("phase = %q", got.Status.Phase)
	}
	if !strings.Contains(got.Status.Message, "dry run") {
		t.Fatalf("message = %q", got.Status.Message)
	}
	if state.count("offline-target") != 0 || state.count("remove-target") != 0 || state.count("unregister-node") != 0 {
		t.Fatalf("dry run mutated the cluster: %v", state.commands)
	}
}

func TestReplacementRefusesLastReplica(t *testing.T) {
	cluster, repl := replacementFixture()
	state := newClusterState()
	// Both targets of chain 900100016 sit on the old node.
	state.targets = []admincli.Target{
		servingTarget(101000000111, 900100016, 10000),
		servingTarget(101000000112, 900100016, 10000),
	}
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSStorageReplacement{}, &storagev1alpha1.ThreeFSCluster{}).
		WithObjects(cluster, repl).
		Build()
	r := &StorageReplacementReconciler{Client: c, Runners: fakeFactory{runner: state.runner()}}

	got := runReplacement(t, r, types.NamespacedName{Namespace: "3fs", Name: "replace-1"})
	if got.Status.Phase != storagev1alpha1.ReplacementPhaseFailed {
		t.Fatalf("phase = %q, want Failed", got.Status.Phase)
	}
	if !strings.Contains(got.Status.Message, "last serving replica") {
		t.Fatalf("message = %q", got.Status.Message)
	}
	if state.count("offline-target") != 0 {
		t.Fatal("must not offline anything")
	}
}

func TestReplacementUploadsChainTableAndCreatesTargets(t *testing.T) {
	cluster, repl := replacementFixture()
	repl.Spec.NewTargets = []storagev1alpha1.NewTarget{{
		TargetID: 102000000111, DiskIndex: 0, ChainID: 900100016,
	}}
	repl.Spec.ChainTable = storagev1alpha1.ChainTableSource{
		ConfigMapName: "chain-table", Key: "chains.csv",
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "chain-table", Namespace: "3fs"},
		Data:       map[string]string{"chains.csv": "chain_id,target_id\n900100016,102000000111\n"},
	}
	state := newClusterState()
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSStorageReplacement{}, &storagev1alpha1.ThreeFSCluster{}).
		WithObjects(cluster, repl, cm).
		Build()
	r := &StorageReplacementReconciler{Client: c, Runners: fakeFactory{runner: state.runner()}}

	got := runReplacement(t, r, types.NamespacedName{Namespace: "3fs", Name: "replace-1"})
	if got.Status.Phase != storagev1alpha1.ReplacementPhaseSucceeded {
		t.Fatalf("phase = %q message=%q steps=%+v", got.Status.Phase, got.Status.Message, got.Status.Steps)
	}
	if state.count("upload-chains") != 1 {
		t.Fatalf("upload-chains called %d times", state.count("upload-chains"))
	}
	if state.count("create-target") != 1 {
		t.Fatalf("create-target called %d times", state.count("create-target"))
	}
	found := false
	for _, u := range state.uploads {
		if strings.Contains(u, "900100016,102000000111") {
			found = true
		}
	}
	if !found {
		t.Fatalf("CSV was not written into the admin-cli pod: %q", state.uploads)
	}
}

func TestReplacementRejectsUnknownNewNode(t *testing.T) {
	cluster, repl := replacementFixture()
	repl.Spec.NewNodeID = 99999
	state := newClusterState()
	c := newFakeClient(t).
		WithStatusSubresource(&storagev1alpha1.ThreeFSStorageReplacement{}, &storagev1alpha1.ThreeFSCluster{}).
		WithObjects(cluster, repl).
		Build()
	r := &StorageReplacementReconciler{Client: c, Runners: fakeFactory{runner: state.runner()}}

	got := runReplacement(t, r, types.NamespacedName{Namespace: "3fs", Name: "replace-1"})
	if got.Status.Phase != storagev1alpha1.ReplacementPhaseFailed {
		t.Fatalf("phase = %q", got.Status.Phase)
	}
	if !strings.Contains(got.Status.Message, "not registered") {
		t.Fatalf("message = %q", got.Status.Message)
	}
}
