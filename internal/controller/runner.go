package controller

import (
	"context"
	"fmt"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	storagev1alpha1 "github.com/Project-Opic/opic-3fs-operator/api/v1alpha1"
	"github.com/Project-Opic/opic-3fs-operator/internal/admincli"
)

// RunnerFactory builds an admin_cli runner for one ThreeFSCluster. Controllers
// depend on the interface, not on the exec implementation, so tests can inject
// a scripted runner without a kubelet or an admin-cli pod.
type RunnerFactory interface {
	RunnerFor(ctx context.Context, cluster *storagev1alpha1.ThreeFSCluster) (admincli.Runner, error)
}

// ExecRunnerFactory produces runners that exec into the chart's admin-cli pod.
type ExecRunnerFactory struct {
	Client     kubernetes.Interface
	RESTConfig *rest.Config
	// AdminCLIPath overrides the binary name inside the pod (default admin_cli).
	AdminCLIPath string
}

// RunnerFor implements RunnerFactory.
func (f *ExecRunnerFactory) RunnerFor(_ context.Context, cluster *storagev1alpha1.ThreeFSCluster) (admincli.Runner, error) {
	if f.Client == nil || f.RESTConfig == nil {
		return nil, fmt.Errorf("exec runner factory needs both a kubernetes client and a rest config")
	}
	spec := cluster.Spec.AdminCLI
	return admincli.NewExecRunner(f.Client, f.RESTConfig, admincli.Config{
		Namespace:       cluster.Namespace,
		PodName:         spec.PodName,
		Container:       spec.Container,
		AdminCLIPath:    f.AdminCLIPath,
		ConfigPath:      spec.ConfigPath,
		ClusterID:       cluster.Spec.ClusterID,
		TokenSecretName: spec.TokenSecretName,
		TokenSecretKey:  spec.TokenSecretKey,
		Timeout:         secondsOrDefault(spec.TimeoutSeconds, 30),
	}), nil
}
