package controller

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
)

// fakeRunner scripts admin_cli without a cluster.
type fakeRunner struct {
	mu     sync.Mutex
	runFn  func(args []string) (string, error)
	execFn func(argv []string, stdin []byte) (string, error)
	runs   [][]string
	execs  [][]string
	inputs [][]byte
}

func (f *fakeRunner) Run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	f.runs = append(f.runs, append([]string(nil), args...))
	f.mu.Unlock()
	if f.runFn == nil {
		return "", fmt.Errorf("unexpected admin_cli call: %v", args)
	}
	return f.runFn(args)
}

func (f *fakeRunner) RunWithInput(ctx context.Context, stdin []byte, args ...string) (string, error) {
	f.mu.Lock()
	f.inputs = append(f.inputs, stdin)
	f.mu.Unlock()
	return f.Run(ctx, args...)
}

func (f *fakeRunner) Exec(_ context.Context, argv []string, stdin []byte) (string, error) {
	f.mu.Lock()
	f.execs = append(f.execs, append([]string(nil), argv...))
	f.inputs = append(f.inputs, stdin)
	f.mu.Unlock()
	if f.execFn != nil {
		return f.execFn(argv, stdin)
	}
	return "", nil
}

func (f *fakeRunner) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.runs))
	for _, args := range f.runs {
		if len(args) > 0 {
			out = append(out, args[0])
		}
	}
	return out
}

func (f *fakeRunner) has(prefix string) bool {
	for _, c := range f.calls() {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

type fakeFactory struct{ runner admincli.Runner }

func (f fakeFactory) RunnerFor(context.Context, *storagev1alpha1.ThreeFSCluster) (admincli.Runner, error) {
	return f.runner, nil
}

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := storagev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func newFakeClient(t *testing.T, objs ...runtime.Object) *fake.ClientBuilder {
	t.Helper()
	builder := fake.NewClientBuilder().WithScheme(newTestScheme(t))
	if len(objs) > 0 {
		builder = builder.WithRuntimeObjects(objs...)
	}
	return builder
}

// renderNodes/… reproduce the exact admin_cli table shapes.
func renderNodes(nodes []admincli.Node) string {
	var b strings.Builder
	b.WriteString("Id     Type     Status               Hostname           Pid  Tags  LastHeartbeatTime    ConfigVersion  ReleaseVersion\n")
	for _, n := range nodes {
		fmt.Fprintf(&b, "%d %s %s %s 1 [] 2026-11-17 08:17:37 0(UPTODATE) %s\n",
			n.ID, n.Type, n.State, n.Hostname, n.Version)
	}
	return b.String()
}

func renderTargets(targets []admincli.Target) string {
	var b strings.Builder
	b.WriteString("TargetId      ChainId    Role  PublicState  LocalState  NodeId  DiskIndex  UsedSize\n")
	for _, t := range targets {
		fmt.Fprintf(&b, "%d %d %s %s %s %d %d 0\n",
			t.ID, t.ChainID, t.Role, t.PublicState, t.LocalState, t.NodeID, t.DiskIndex)
	}
	return b.String()
}

func renderChains(chains []admincli.Chain) string {
	var b strings.Builder
	b.WriteString("ChainId    ReferencedBy  ChainVersion  Status   PreferredOrder  Target  Target\n")
	for _, c := range chains {
		fmt.Fprintf(&b, "%d %d %d %s [] 101000000111(SERVING-UPTODATE) 101000100111(SERVING-UPTODATE)\n",
			c.ID, c.ReferencedBy, c.Version, c.Status)
	}
	return b.String()
}

func servingTarget(id, chain uint64, node uint32) admincli.Target {
	return admincli.Target{
		ID: id, ChainID: chain, Role: "HEAD",
		PublicState: "SERVING", LocalState: "UPTODATE", NodeID: node, DiskIndex: 0,
	}
}
