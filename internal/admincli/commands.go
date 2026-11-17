package admincli

import (
	"fmt"
	"strconv"
)

// Commands are pure builders. Every flag below was taken from the 3FS source
// (src/client/cli/admin/*.cc) and verified against a live cluster, so the
// operator cannot drift into inventing flags.

// ListNodes returns the list-nodes command.
func ListNodes() []string { return []string{"list-nodes"} }

// ListTargets returns the list-targets command.
func ListTargets() []string { return []string{"list-targets"} }

// ListChains returns the list-chains command.
func ListChains() []string { return []string{"list-chains"} }

// OfflineTarget marks a target offline.
// admin_cli offline-target --target-id=<id> [--node-id=<id>] [--force]
func OfflineTarget(targetID uint64, nodeID *uint32, force bool) []string {
	args := []string{"offline-target", "--target-id=" + strconv.FormatUint(targetID, 10)}
	if nodeID != nil {
		args = append(args, "--node-id="+strconv.FormatUint(uint64(*nodeID), 10))
	}
	if force {
		args = append(args, "--force")
	}
	return args
}

// RemoveTarget removes an offline target from its chain.
// admin_cli remove-target --node-id=<id> --target-id=<id> [--force]
func RemoveTarget(nodeID uint32, targetID uint64, force bool) []string {
	args := []string{
		"remove-target",
		"--node-id=" + strconv.FormatUint(uint64(nodeID), 10),
		"--target-id=" + strconv.FormatUint(targetID, 10),
	}
	if force {
		args = append(args, "--force")
	}
	return args
}

// CreateTarget creates a target on a storage node.
// admin_cli create-target --node-id --disk-index --target-id --chain-id
func CreateTarget(nodeID, diskIndex uint32, targetID, chainID uint64) []string {
	return []string{
		"create-target",
		"--node-id=" + strconv.FormatUint(uint64(nodeID), 10),
		"--disk-index=" + strconv.FormatUint(uint64(diskIndex), 10),
		"--target-id=" + strconv.FormatUint(targetID, 10),
		"--chain-id=" + strconv.FormatUint(chainID, 10),
	}
}

// RegisterNode registers a node id with a node type (MGMTD/META/STORAGE).
func RegisterNode(nodeID uint32, nodeType string) []string {
	return []string{"register-node", strconv.FormatUint(uint64(nodeID), 10), nodeType}
}

// UnregisterNode removes a node after its targets are gone.
func UnregisterNode(nodeID uint32, nodeType string) []string {
	return []string{"unregister-node", strconv.FormatUint(uint64(nodeID), 10), nodeType}
}

// UploadChains uploads a chain table CSV that already lives in the pod.
func UploadChains(csvPath string) []string {
	return []string{"upload-chains", csvPath}
}

// DumpChainTable dumps a chain table to a CSV path inside the pod.
func DumpChainTable(tableID, version uint32, csvPath string) []string {
	return []string{
		"dump-chain-table",
		strconv.FormatUint(uint64(tableID), 10),
		"-v", strconv.FormatUint(uint64(version), 10),
		csvPath,
	}
}

// WriteFileCommand is the shell helper used to place a chain table CSV into the
// admin-cli pod before UploadChains runs.
func WriteFileCommand(path string) []string {
	return []string{"sh", "-c", fmt.Sprintf("cat > %q", path)}
}
