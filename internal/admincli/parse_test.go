package admincli

import (
	"reflect"
	"testing"
)

// Captured from the UAT cluster (3FS 250228-dev-1-999999-487d710d).
const nodesOut = `Id     Type     Status               Hostname           Pid  Tags  LastHeartbeatTime    ConfigVersion  ReleaseVersion
2      MGMTD    PRIMARY_MGMTD        mgmtd-3fs-2        1    []    N/A                  0(UPTODATE)    250228-dev-1-999999-487d710d
1      MGMTD    HEARTBEAT_CONNECTED  mgmtd-3fs-1        1    []    2026-11-17 08:17:37  0(UPTODATE)    250228-dev-1-999999-487d710d
100    META     HEARTBEAT_CONNECTED  meta-3fs-100       1    []    2026-11-17 08:17:30  0(UPTODATE)    250228-dev-1-999999-487d710d
`

const targetsOut = `TargetId      ChainId    Role  PublicState  LocalState  NodeId  DiskIndex  UsedSize
101000000111  900100016  HEAD  SERVING      UPTODATE    10000   0          0
101000100111  900100016  TAIL  SERVING      UPTODATE    10001   0          0
101000000112  900100017  HEAD  OFFLINE       UPTODATE    10000   0          0
`

const chainsOut = `ChainId    ReferencedBy  ChainVersion  Status   PreferredOrder  Target                          Target
900100001  1             8             SERVING  []              101000000101(SERVING-UPTODATE)  101000200101(SERVING-UPTODATE)
900100002  1             8             SERVING  []              101000000102(SERVING-UPTODATE)  101000200102(SERVING-UPTODATE)
`

func TestParseNodes(t *testing.T) {
	nodes, err := ParseNodes(nodesOut)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(nodes) != 3 {
		t.Fatalf("want 3 nodes, got %d", len(nodes))
	}
	want := Node{ID: 2, Type: "MGMTD", State: "PRIMARY_MGMTD", Hostname: "mgmtd-3fs-2", Version: "250228-dev-1-999999-487d710d"}
	if nodes[0] != want {
		t.Fatalf("node[0] = %+v", nodes[0])
	}
	if v := ReleaseVersion(nodes); v != "250228-dev-1-999999-487d710d" {
		t.Fatalf("release version = %q", v)
	}
	nodes[1].Version = "other"
	if v := ReleaseVersion(nodes); v != "" {
		t.Fatalf("mixed versions must return empty, got %q", v)
	}
}

func TestParseTargets(t *testing.T) {
	targets, err := ParseTargets(targetsOut)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(targets) != 3 {
		t.Fatalf("want 3 targets, got %d", len(targets))
	}
	want := Target{ID: 101000000111, ChainID: 900100016, Role: "HEAD", PublicState: "SERVING", LocalState: "UPTODATE", NodeID: 10000, DiskIndex: 0}
	if targets[0] != want {
		t.Fatalf("target[0] = %+v", targets[0])
	}
	if !targets[0].Healthy() || targets[2].Healthy() {
		t.Fatal("health classification is wrong")
	}
}

func TestParseChains(t *testing.T) {
	chains, err := ParseChains(chainsOut)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(chains) != 2 {
		t.Fatalf("want 2 chains, got %d", len(chains))
	}
	if chains[0].ID != 900100001 || chains[0].Version != 8 || chains[0].Status != "SERVING" || chains[0].Targets != 2 {
		t.Fatalf("chain[0] = %+v", chains[0])
	}
}

func TestParseRejectsGarbage(t *testing.T) {
	if _, err := ParseNodes(""); err == nil {
		t.Fatal("empty output must fail")
	}
	if _, err := ParseTargets("TargetId ChainId Role\nnotanumber 1 HEAD SERVING UPTODATE 1 0 0\n"); err == nil {
		t.Fatal("bad id must fail")
	}
	if _, err := ParseNodes("Id Type Status Hostname\n1 MGMTD UP\n"); err == nil {
		t.Fatal("short row must fail")
	}
}

func TestCommandBuilders(t *testing.T) {
	force := true
	node := uint32(7)
	cases := []struct {
		got  []string
		want []string
	}{
		{ListNodes(), []string{"list-nodes"}},
		{ListTargets(), []string{"list-targets"}},
		{ListChains(), []string{"list-chains"}},
		{OfflineTarget(123, &node, false), []string{"offline-target", "--target-id=123", "--node-id=7"}},
		{OfflineTarget(123, nil, force), []string{"offline-target", "--target-id=123", "--force"}},
		{RemoveTarget(7, 123, true), []string{"remove-target", "--node-id=7", "--target-id=123", "--force"}},
		{CreateTarget(7, 0, 102000000111, 900100016), []string{
			"create-target", "--node-id=7", "--disk-index=0",
			"--target-id=102000000111", "--chain-id=900100016",
		}},
		{RegisterNode(7, "STORAGE"), []string{"register-node", "7", "STORAGE"}},
		{UnregisterNode(7, "STORAGE"), []string{"unregister-node", "7", "STORAGE"}},
		{UploadChains("/tmp/chains.csv"), []string{"upload-chains", "/tmp/chains.csv"}},
		{DumpChainTable(1, 8, "/tmp/dump.csv"), []string{"dump-chain-table", "1", "-v", "8", "/tmp/dump.csv"}},
	}
	for _, c := range cases {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Fatalf("got %v, want %v", c.got, c.want)
		}
	}
}

func TestConfigDefaults(t *testing.T) {
	cfg := Config{Namespace: "3fs"}.WithDefaults()
	if cfg.PodName != "admin-cli-3fs" || cfg.Container != "admin-cli" || cfg.AdminCLIPath != "admin_cli" ||
		cfg.ConfigPath != "/etc/3fs/admin_cli.toml" || cfg.ClusterID != "containerized" ||
		cfg.TokenSecretName != "root-token-3fs" || cfg.TokenSecretKey != "token" {
		t.Fatalf("defaults = %+v", cfg)
	}
	if cfg.Timeout.Seconds() != 30 {
		t.Fatalf("timeout = %v", cfg.Timeout)
	}
}
