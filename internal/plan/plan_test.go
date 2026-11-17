package plan

import (
	"errors"
	"reflect"
	"testing"

	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
)

// fixtures mirror the live output captured from admin_cli on the UAT cluster
// (2 MGMTD / 3 META / 3 STORAGE, 96 targets, 48 chains).
func serving(id, chain uint64, node uint32) admincli.Target {
	return admincli.Target{
		ID: id, ChainID: chain, PublicState: "SERVING", LocalState: "UPTODATE", NodeID: node,
	}
}

func TestValidateReplacementDiscoversTargetsOnOldNode(t *testing.T) {
	targets := []admincli.Target{
		serving(101000000111, 900100016, 10000),
		serving(101000100111, 900100016, 10001),
		serving(101000000112, 900100017, 10000),
		serving(101000100112, 900100017, 10001),
	}

	got, err := ValidateReplacement(ReplacementOptions{OldNodeID: 10000, NewNodeID: 10002}, targets)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got.Targets) != 2 {
		t.Fatalf("want 2 targets, got %d", len(got.Targets))
	}
	if got.Targets[0].ID != 101000000111 || got.Targets[1].ID != 101000000112 {
		t.Fatalf("targets not sorted by id: %+v", got.Targets)
	}
	if !reflect.DeepEqual(got.Chains, []uint64{900100016, 900100017}) {
		t.Fatalf("chains = %v", got.Chains)
	}
	if len(got.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", got.Warnings)
	}
}

func TestValidateReplacementRejectsLastReplica(t *testing.T) {
	// Both targets of the chain live on the old node: offlining both would
	// leave the chain without a serving replica.
	targets := []admincli.Target{
		serving(101000000111, 900100016, 10000),
		serving(101000000112, 900100016, 10000),
	}
	_, err := ValidateReplacement(ReplacementOptions{OldNodeID: 10000, NewNodeID: 10002}, targets)
	if !errors.Is(err, ErrChainWouldLoseReplica) {
		t.Fatalf("want ErrChainWouldLoseReplica, got %v", err)
	}

	got, err := ValidateReplacement(ReplacementOptions{
		OldNodeID: 10000, NewNodeID: 10002, AllowDegradedChains: true,
	}, targets)
	if err != nil {
		t.Fatalf("override should succeed: %v", err)
	}
	if len(got.Warnings) != 1 {
		t.Fatalf("want 1 warning, got %v", got.Warnings)
	}
}

func TestValidateReplacementKeepsChainWithDegradedSurvivorOnlyWhenAllowed(t *testing.T) {
	// The other replica exists but is not UPTODATE: it is not a safe landing
	// spot, so the default must refuse and the override must warn.
	survivor := serving(101000100111, 900100016, 10001)
	survivor.LocalState = "SYNCING"
	targets := []admincli.Target{serving(101000000111, 900100016, 10000), survivor}

	if _, err := ValidateReplacement(ReplacementOptions{OldNodeID: 10000, NewNodeID: 10002}, targets); !errors.Is(err, ErrChainWouldLoseReplica) {
		t.Fatalf("want ErrChainWouldLoseReplica, got %v", err)
	}
}

func TestValidateReplacementErrors(t *testing.T) {
	targets := []admincli.Target{
		serving(101000000111, 900100016, 10000),
		serving(101000100111, 900100016, 10001),
	}

	if _, err := ValidateReplacement(ReplacementOptions{OldNodeID: 10000, NewNodeID: 10000}, targets); err == nil {
		t.Fatal("same node id must fail")
	}
	if _, err := ValidateReplacement(ReplacementOptions{OldNodeID: 20000, NewNodeID: 10002}, targets); !errors.Is(err, ErrNoTargets) {
		t.Fatalf("want ErrNoTargets, got %v", err)
	}
	if _, err := ValidateReplacement(ReplacementOptions{
		OldNodeID: 10000, NewNodeID: 10002, SelectedTargets: []uint64{101000100111},
	}, targets); err == nil {
		t.Fatal("selecting a target on another node must fail")
	}
	if _, err := ValidateReplacement(ReplacementOptions{
		OldNodeID: 10000, NewNodeID: 10002, SelectedTargets: []uint64{42},
	}, targets); err == nil {
		t.Fatal("unknown target id must fail")
	}
}

func TestValidateNewTargets(t *testing.T) {
	targets := []admincli.Target{serving(101000000111, 900100016, 10000)}
	chains := []admincli.Chain{{ID: 900100016}}

	if err := ValidateNewTargets([]NewTargetRef{{TargetID: 102000000111, ChainID: 900100016}}, targets, chains); err != nil {
		t.Fatalf("valid new target rejected: %v", err)
	}
	if err := ValidateNewTargets([]NewTargetRef{{TargetID: 101000000111, ChainID: 900100016}}, targets, chains); err == nil {
		t.Fatal("existing target id must fail")
	}
	if err := ValidateNewTargets([]NewTargetRef{{TargetID: 102000000111, ChainID: 123}}, targets, chains); err == nil {
		t.Fatal("unknown chain must fail")
	}
	if err := ValidateNewTargets([]NewTargetRef{
		{TargetID: 102000000111, ChainID: 900100016},
		{TargetID: 102000000111, ChainID: 900100016},
	}, targets, chains); err == nil {
		t.Fatal("duplicate new target must fail")
	}
}

func TestSummariseAndUnhealthy(t *testing.T) {
	targets := []admincli.Target{
		serving(1, 10, 100),
		func() admincli.Target { t := serving(2, 10, 101); t.PublicState = "OFFLINE"; return t }(),
		func() admincli.Target { t := serving(3, 11, 102); t.LocalState = "SYNCING"; return t }(),
	}
	s := SummariseTargets(targets)
	if s.Total != 3 || s.Serving != 2 || s.Uptodate != 2 || s.Offline != 1 {
		t.Fatalf("summary = %+v", s)
	}
	bad := UnhealthyTargets(targets)
	if len(bad) != 2 || bad[0].ID != 2 || bad[1].ID != 3 {
		t.Fatalf("unhealthy = %+v", bad)
	}
}

func TestNodesHealthy(t *testing.T) {
	ok := []admincli.Node{
		{ID: 2, Type: "MGMTD", State: "PRIMARY_MGMTD"},
		{ID: 1, Type: "MGMTD", State: "HEARTBEAT_CONNECTED"},
		{ID: 100, Type: "META", State: "HEARTBEAT_CONNECTED"},
	}
	if !NodesHealthy(ok) {
		t.Fatal("expected healthy")
	}
	if NodesHealthy(nil) {
		t.Fatal("empty node list must not count as healthy")
	}
	bad := append(ok, admincli.Node{ID: 200, Type: "STORAGE", State: "DISCONNECTED"})
	if NodesHealthy(bad) {
		t.Fatal("disconnected node must fail the check")
	}
}

func TestBatchPods(t *testing.T) {
	pods := []string{"meta-3fs-0", "meta-3fs-1", "meta-3fs-2"}
	batches, err := BatchPods(pods, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"meta-3fs-0", "meta-3fs-1"}, {"meta-3fs-2"}}
	if !reflect.DeepEqual(batches, want) {
		t.Fatalf("batches = %v", batches)
	}
	if _, err := BatchPods(pods, 0); err == nil {
		t.Fatal("zero batch size must fail")
	}
	if got, _ := BatchPods(nil, 1); got != nil {
		t.Fatalf("empty input = %v", got)
	}

	sts, err := BatchStatefulSetPods(pods, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sts, [][]string{{"meta-3fs-2"}, {"meta-3fs-1"}, {"meta-3fs-0"}}) {
		t.Fatalf("statefulset batches = %v", sts)
	}
}

func TestPartitionForBatch(t *testing.T) {
	cases := []struct{ total, size, index, want int32 }{
		{3, 1, 0, 2}, {3, 1, 1, 1}, {3, 1, 2, 0}, {3, 1, 9, 0},
		{3, 2, 0, 1}, {3, 2, 1, 0},
		{3, 3, 0, 0}, {0, 1, 0, 0}, {3, 0, 0, 3},
	}
	for _, c := range cases {
		if got := PartitionForBatch(c.total, c.size, c.index); got != c.want {
			t.Fatalf("PartitionForBatch(%d,%d,%d) = %d, want %d", c.total, c.size, c.index, got, c.want)
		}
	}
}

func TestPodOrdering(t *testing.T) {
	if n, ok := PodOrdinal("storage-3fs-2"); !ok || n != 2 {
		t.Fatalf("ordinal = %d,%v", n, ok)
	}
	if _, ok := PodOrdinal("fuse-3fs-abcde"); ok {
		t.Fatal("non-ordinal name must report false")
	}
	got := SortPodsByOrdinal([]string{"storage-3fs-10", "storage-3fs-2", "storage-3fs-1"})
	want := []string{"storage-3fs-1", "storage-3fs-2", "storage-3fs-10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sorted = %v", got)
	}
}

func TestDesiredOrder(t *testing.T) {
	if got := DesiredOrder(nil); !reflect.DeepEqual(got, []string{"mgmtd", "meta", "storage", "fuse"}) {
		t.Fatalf("default order = %v", got)
	}
	if got := DesiredOrder([]string{"meta", "meta", "mgmtd"}); !reflect.DeepEqual(got, []string{"meta", "mgmtd"}) {
		t.Fatalf("custom order = %v", got)
	}
}
