package admincli

import (
	"fmt"
	"strconv"
	"strings"
)

// Node is one row of admin_cli list-nodes.
//
// Live output (columns: Id Type Status Hostname Pid Tags LastHeartbeatTime
// ConfigVersion ReleaseVersion):
//
//	2      MGMTD    PRIMARY_MGMTD        mgmtd-3fs-2        1    []    N/A                  0(UPTODATE)    250228-dev-1-999999-487d710d
type Node struct {
	ID       uint32
	Type     string
	State    string
	Hostname string
	Version  string
}

// Target is one row of admin_cli list-targets.
//
// Live output: TargetId ChainId Role PublicState LocalState NodeId DiskIndex UsedSize
type Target struct {
	ID          uint64
	ChainID     uint64
	Role        string
	PublicState string
	LocalState  string
	NodeID      uint32
	DiskIndex   uint32
}

// Serving reports whether the target is usable by clients.
func (t Target) Serving() bool { return t.PublicState == "SERVING" }

// UpToDate reports whether the target finished syncing.
func (t Target) UpToDate() bool { return t.LocalState == "UPTODATE" }

// Healthy reports SERVING+UPTODATE.
func (t Target) Healthy() bool { return t.Serving() && t.UpToDate() }

// Chain is one row of admin_cli list-chains.
type Chain struct {
	ID           uint64
	ReferencedBy uint64
	Version      uint32
	Status       string
	Targets      int
}

// ParseNodes parses list-nodes output.
func ParseNodes(out string) ([]Node, error) {
	rows, err := dataRows(out)
	if err != nil {
		return nil, err
	}
	nodes := make([]Node, 0, len(rows))
	for i, f := range rows {
		if len(f) < 8 {
			return nil, fmt.Errorf("list-nodes row %d: want >=8 fields, got %d (%q)", i+2, len(f), strings.Join(f, " "))
		}
		id, err := strconv.ParseUint(f[0], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("list-nodes row %d: id %q: %w", i+2, f[0], err)
		}
		nodes = append(nodes, Node{
			ID:       uint32(id),
			Type:     f[1],
			State:    f[2],
			Hostname: f[3],
			Version:  f[len(f)-1],
		})
	}
	return nodes, nil
}

// ParseTargets parses list-targets output.
func ParseTargets(out string) ([]Target, error) {
	rows, err := dataRows(out)
	if err != nil {
		return nil, err
	}
	targets := make([]Target, 0, len(rows))
	for i, f := range rows {
		if len(f) < 8 {
			return nil, fmt.Errorf("list-targets row %d: want >=8 fields, got %d (%q)", i+2, len(f), strings.Join(f, " "))
		}
		id, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("list-targets row %d: target id %q: %w", i+2, f[0], err)
		}
		chain, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("list-targets row %d: chain id %q: %w", i+2, f[1], err)
		}
		node, err := strconv.ParseUint(f[5], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("list-targets row %d: node id %q: %w", i+2, f[5], err)
		}
		disk, err := strconv.ParseUint(f[6], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("list-targets row %d: disk index %q: %w", i+2, f[6], err)
		}
		targets = append(targets, Target{
			ID:          id,
			ChainID:     chain,
			Role:        f[2],
			PublicState: f[3],
			LocalState:  f[4],
			NodeID:      uint32(node),
			DiskIndex:   uint32(disk),
		})
	}
	return targets, nil
}

// ParseChains parses list-chains output.
func ParseChains(out string) ([]Chain, error) {
	rows, err := dataRows(out)
	if err != nil {
		return nil, err
	}
	chains := make([]Chain, 0, len(rows))
	for i, f := range rows {
		if len(f) < 5 {
			return nil, fmt.Errorf("list-chains row %d: want >=5 fields, got %d", i+2, len(f))
		}
		id, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("list-chains row %d: chain id %q: %w", i+2, f[0], err)
		}
		refBy, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("list-chains row %d: referencedBy %q: %w", i+2, f[1], err)
		}
		ver, err := strconv.ParseUint(f[2], 10, 32)
		if err != nil {
			return nil, fmt.Errorf("list-chains row %d: version %q: %w", i+2, f[2], err)
		}
		// Remaining fields are targets rendered as <id>(<public>-<local>).
		targets := 0
		for _, field := range f[5:] {
			if strings.Contains(field, "(") {
				targets++
			}
		}
		chains = append(chains, Chain{
			ID:           id,
			ReferencedBy: refBy,
			Version:      uint32(ver),
			Status:       f[3],
			Targets:      targets,
		})
	}
	return chains, nil
}

// ReleaseVersion digests the /status from nodes, returning the uniform version
// or an empty string when versions differ or the list is empty.
func ReleaseVersion(nodes []Node) string {
	version := ""
	for _, n := range nodes {
		if n.Version == "" {
			continue
		}
		if version == "" {
			version = n.Version
			continue
		}
		if version != n.Version {
			return ""
		}
	}
	return version
}

// dataRows splits command output into whitespace-separated rows, dropping the
// header line and blank lines.
func dataRows(out string) ([][]string, error) {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	rows := make([][]string, 0, len(lines))
	headerSeen := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !headerSeen {
			headerSeen = true
			continue
		}
		rows = append(rows, strings.Fields(line))
	}
	if !headerSeen {
		return nil, fmt.Errorf("empty output (no header)")
	}
	return rows, nil
}
