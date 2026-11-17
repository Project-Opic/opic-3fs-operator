// Package plan contains the pure decision logic of the day-2 operator:
// what a storage replacement may touch, and how an upgrade is sliced into
// batches. Nothing here talks to Kubernetes or to admin_cli, so every rule is
// unit-testable against captured command output.
package plan

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
)

// Errors returned by this package are wrapped by the controllers into a Failed
// phase, so keep them descriptive and free of stack traces.
var (
	// ErrNoTargets means the replacement selected nothing to offline.
	ErrNoTargets = fmt.Errorf("no target selected")
	// ErrChainWouldLoseReplica means offlining would leave a chain with no
	// serving target and AllowDegradedChains is false.
	ErrChainWouldLoseReplica = fmt.Errorf("chain would lose its last serving replica")
)

// Replacement describes a validated storage node swap.
type Replacement struct {
	// OldNodeID is the node being drained.
	OldNodeID uint32
	// NewNodeID is the spare node taking over.
	NewNodeID uint32
	// Targets are the targets to offline, in a stable order.
	Targets []admincli.Target
	// Chains lists the affected chain ids, deduplicated and sorted.
	Chains []uint64
	// Warnings are non-fatal findings worth surfacing in status.
	Warnings []string
}

// ReplacementOptions are the inputs that come from the CR plus the cluster
// defaults.
type ReplacementOptions struct {
	OldNodeID uint32
	NewNodeID uint32
	// SelectedTargets limits the work; empty means "every target on OldNodeID".
	SelectedTargets []uint64
	// AllowDegradedChains permits leaving a chain without a serving replica.
	AllowDegradedChains bool
}

// ValidateReplacement checks a node swap against the live target/chain view.
//
// Rules, in order:
//  1. old and new node must differ;
//  2. at least one target must be selected (explicitly or by discovery);
//  3. every selected target must exist and belong to the old node;
//  4. for every affected chain, at least one other target must stay healthy
//     (SERVING + UPTODATE) after the offline set is removed, unless
//     AllowDegradedChains is set.
func ValidateReplacement(opts ReplacementOptions, targets []admincli.Target) (Replacement, error) {
	if opts.OldNodeID == opts.NewNodeID {
		return Replacement{}, fmt.Errorf("oldNodeID and newNodeID are both %d", opts.OldNodeID)
	}

	byID := make(map[uint64]admincli.Target, len(targets))
	byChain := make(map[uint64][]admincli.Target, len(targets))
	for _, t := range targets {
		byID[t.ID] = t
		byChain[t.ChainID] = append(byChain[t.ChainID], t)
	}

	selected := make(map[uint64]struct{}, len(opts.SelectedTargets))
	if len(opts.SelectedTargets) == 0 {
		for _, t := range targets {
			if t.NodeID == opts.OldNodeID {
				selected[t.ID] = struct{}{}
			}
		}
	} else {
		for _, id := range opts.SelectedTargets {
			if _, ok := byID[id]; !ok {
				return Replacement{}, fmt.Errorf("target %d does not exist", id)
			}
			selected[id] = struct{}{}
		}
	}

	if len(selected) == 0 {
		return Replacement{}, fmt.Errorf("%w: node %d has no targets", ErrNoTargets, opts.OldNodeID)
	}

	result := Replacement{OldNodeID: opts.OldNodeID, NewNodeID: opts.NewNodeID}
	chainSet := make(map[uint64]struct{}, len(selected))
	for id := range selected {
		t := byID[id]
		if t.NodeID != opts.OldNodeID {
			return Replacement{}, fmt.Errorf("target %d belongs to node %d, not old node %d", id, t.NodeID, opts.OldNodeID)
		}
		result.Targets = append(result.Targets, t)
		chainSet[t.ChainID] = struct{}{}
	}
	sort.Slice(result.Targets, func(i, j int) bool { return result.Targets[i].ID < result.Targets[j].ID })
	for id := range chainSet {
		result.Chains = append(result.Chains, id)
	}
	sort.Slice(result.Chains, func(i, j int) bool { return result.Chains[i] < result.Chains[j] })

	for _, chainID := range result.Chains {
		remaining := 0
		for _, t := range byChain[chainID] {
			if _, offlining := selected[t.ID]; offlining {
				continue
			}
			if t.Healthy() {
				remaining++
			}
		}
		if remaining == 0 {
			if !opts.AllowDegradedChains {
				return Replacement{}, fmt.Errorf("%w: chain %d has no other healthy target; set spec.allowDegradedChains to override", ErrChainWouldLoseReplica, chainID)
			}
			result.Warnings = append(result.Warnings,
				fmt.Sprintf("chain %d will have no serving replica after offline", chainID))
		}
	}
	return result, nil
}

// ValidateNewTargets checks the targets the CR wants to create on the spare
// node: ids must be unique and unpublished, and every chain must already exist
// in the uploaded chain table.
func ValidateNewTargets(newTargets []NewTargetRef, targets []admincli.Target, chains []admincli.Chain) error {
	existingTargets := make(map[uint64]struct{}, len(targets))
	for _, t := range targets {
		existingTargets[t.ID] = struct{}{}
	}
	existingChains := make(map[uint64]struct{}, len(chains))
	for _, c := range chains {
		existingChains[c.ID] = struct{}{}
	}

	seen := make(map[uint64]struct{}, len(newTargets))
	for _, nt := range newTargets {
		if _, dup := seen[nt.TargetID]; dup {
			return fmt.Errorf("duplicate new target %d", nt.TargetID)
		}
		seen[nt.TargetID] = struct{}{}
		if _, exists := existingTargets[nt.TargetID]; exists {
			return fmt.Errorf("new target %d already exists", nt.TargetID)
		}
		if _, ok := existingChains[nt.ChainID]; !ok {
			return fmt.Errorf("new target %d references unknown chain %d", nt.TargetID, nt.ChainID)
		}
	}
	return nil
}

// NewTargetRef is the subset of the CRD that ValidateNewTargets needs.
type NewTargetRef struct {
	TargetID uint64
	ChainID  uint64
}

// HealthSummary aggregates list-targets output for status reporting.
type HealthSummary struct {
	Total    int32
	Serving  int32
	Uptodate int32
	Offline  int32
	// Chains is filled by the caller from list-chains.
	Chains int32
}

// SummariseTargets counts target states.
func SummariseTargets(targets []admincli.Target) HealthSummary {
	var s HealthSummary
	s.Total = int32(len(targets))
	for _, t := range targets {
		if t.Serving() {
			s.Serving++
		}
		if t.UpToDate() {
			s.Uptodate++
		}
		if t.PublicState == "OFFLINE" {
			s.Offline++
		}
	}
	return s
}

// UnhealthyTargets returns the targets that are not SERVING+UPTODATE.
func UnhealthyTargets(targets []admincli.Target) []admincli.Target {
	var out []admincli.Target
	for _, t := range targets {
		if !t.Healthy() {
			out = append(out, t)
		}
	}
	return out
}

// NodesHealthy reports whether every node is either HEARTBEAT_CONNECTED or
// PRIMARY_MGMTD.
func NodesHealthy(nodes []admincli.Node) bool {
	for _, n := range nodes {
		switch n.State {
		case "HEARTBEAT_CONNECTED", "PRIMARY_MGMTD":
		default:
			return false
		}
	}
	return len(nodes) > 0
}

// DesiredOrder returns the component upgrade order, defaulting to
// mgmtd → meta → storage → fuse (control plane first, clients last).
func DesiredOrder(requested []string) []string {
	if len(requested) == 0 {
		return []string{"mgmtd", "meta", "storage", "fuse"}
	}
	out := make([]string, 0, len(requested))
	seen := make(map[string]struct{}, len(requested))
	for _, c := range requested {
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	return out
}

// BatchPods splits pod names into batches of at most size, preserving order.
// It returns an error for a non-positive size instead of silently coercing it.
func BatchPods(pods []string, size int32) ([][]string, error) {
	if size <= 0 {
		return nil, fmt.Errorf("batch size must be positive, got %d", size)
	}
	if len(pods) == 0 {
		return nil, nil
	}
	var batches [][]string
	for start := 0; start < len(pods); start += int(size) {
		end := start + int(size)
		if end > len(pods) {
			end = len(pods)
		}
		batches = append(batches, append([]string(nil), pods[start:end]...))
	}
	return batches, nil
}

// BatchStatefulSetPods orders pods by ordinal descending and chunks them, so
// batch 0 is the highest ordinal — matching how StatefulSet partition based
// rolling updates proceed. DaemonSet pods should use BatchPods instead.
func BatchStatefulSetPods(pods []string, size int32) ([][]string, error) {
	if size <= 0 {
		return nil, fmt.Errorf("batch size must be positive, got %d", size)
	}
	sorted := SortPodsByOrdinal(pods)
	slices.Reverse(sorted)
	return BatchPods(sorted, size)
}

// PartitionForBatch returns the StatefulSet updateStrategy partition that makes
// exactly the highest `(batchIndex+1)*batchSize` ordinals eligible for update.
// StatefulSet rolls ordinals >= partition, so calling it with 0,1,2,... walks
// the set from the top down; once the value reaches 0 every pod is eligible.
func PartitionForBatch(total, batchSize, batchIndex int32) int32 {
	if total <= 0 {
		return 0
	}
	if batchIndex < 0 {
		batchIndex = 0
	}
	updated := (batchIndex + 1) * batchSize
	if updated >= total {
		return 0
	}
	if updated <= 0 {
		return total
	}
	return total - updated
}

// PodOrdinal extracts the ordinal suffix from a StatefulSet pod name, e.g.
// "storage-3fs-2" → 2. ok is false when the name has no numeric suffix.
func PodOrdinal(name string) (int32, bool) {
	idx := strings.LastIndex(name, "-")
	if idx < 0 || idx == len(name)-1 {
		return 0, false
	}
	n, err := strconv.ParseInt(name[idx+1:], 10, 32)
	if err != nil {
		return 0, false
	}
	return int32(n), true
}

// SortPodsByOrdinal orders StatefulSet pods ascending by ordinal, falling back
// to lexical order for non-ordinal names (DaemonSets).
func SortPodsByOrdinal(pods []string) []string {
	out := append([]string(nil), pods...)
	sort.SliceStable(out, func(i, j int) bool {
		oi, iok := PodOrdinal(out[i])
		oj, jok := PodOrdinal(out[j])
		if iok && jok && oi != oj {
			return oi < oj
		}
		if iok != jok {
			return iok
		}
		return out[i] < out[j]
	})
	return out
}
