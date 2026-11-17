// Package admincli talks to a running 3FS cluster through the admin-cli pod
// that the Helm chart deploys. It contains no cluster logic: command builders
// are pure functions, execution is behind the Runner interface so controller
// tests can substitute a fake.
package admincli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
)

// Runner executes admin_cli invocations.
type Runner interface {
	// Run executes admin_cli with args and returns stdout.
	Run(ctx context.Context, args ...string) (string, error)
	// RunWithInput feeds stdin to admin_cli (used for shell helpers writing
	// files into the admin-cli pod).
	RunWithInput(ctx context.Context, stdin []byte, args ...string) (string, error)
	// Exec runs an arbitrary argv in the admin-cli pod. It exists for small
	// shell helpers (`sh -c 'cat > /tmp/x.csv'`); 3FS operations must go
	// through Run.
	Exec(ctx context.Context, argv []string, stdin []byte) (string, error)
}

// Config locates the admin CLI inside the cluster.
type Config struct {
	Namespace       string
	PodName         string
	Container       string
	AdminCLIPath    string
	ConfigPath      string
	ClusterID       string
	TokenSecretName string
	TokenSecretKey  string
	Timeout         time.Duration
}

// WithDefaults fills unset fields with the values the chart uses.
func (c Config) WithDefaults() Config {
	if c.PodName == "" {
		c.PodName = "admin-cli-3fs"
	}
	if c.Container == "" {
		c.Container = "admin-cli"
	}
	if c.AdminCLIPath == "" {
		c.AdminCLIPath = "admin_cli"
	}
	if c.ConfigPath == "" {
		c.ConfigPath = "/etc/3fs/admin_cli.toml"
	}
	if c.ClusterID == "" {
		c.ClusterID = "containerized"
	}
	if c.TokenSecretName == "" {
		c.TokenSecretName = "root-token-3fs"
	}
	if c.TokenSecretKey == "" {
		c.TokenSecretKey = "token"
	}
	if c.Timeout <= 0 {
		c.Timeout = 30 * time.Second
	}
	return c
}

// ExecRunner implements Runner through the Kubernetes exec subresource.
type ExecRunner struct {
	Client     kubernetes.Interface
	RESTConfig *rest.Config
	Cfg        Config

	token string
}

// NewExecRunner builds a runner for one ThreeFSCluster.
func NewExecRunner(client kubernetes.Interface, cfg *rest.Config, c Config) *ExecRunner {
	return &ExecRunner{Client: client, RESTConfig: cfg, Cfg: c.WithDefaults()}
}

func (r *ExecRunner) ensureToken(ctx context.Context) error {
	if r.token != "" {
		return nil
	}
	secret, err := r.Client.CoreV1().Secrets(r.Cfg.Namespace).Get(ctx, r.Cfg.TokenSecretName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read token secret %s/%s: %w", r.Cfg.Namespace, r.Cfg.TokenSecretName, err)
	}
	raw, ok := secret.Data[r.Cfg.TokenSecretKey]
	if !ok || len(bytes.TrimSpace(raw)) == 0 {
		return fmt.Errorf("secret %s/%s has no key %q", r.Cfg.Namespace, r.Cfg.TokenSecretName, r.Cfg.TokenSecretKey)
	}
	r.token = strings.TrimSpace(string(raw))
	return nil
}

// Run implements Runner.
func (r *ExecRunner) Run(ctx context.Context, args ...string) (string, error) {
	if err := r.ensureToken(ctx); err != nil {
		return "", err
	}
	argv := append([]string{
		r.Cfg.AdminCLIPath,
		"--cfg", r.Cfg.ConfigPath,
		"--config.cluster_id=" + r.Cfg.ClusterID,
		"--config.user_info.token=" + r.token,
	}, args...)
	return r.Exec(ctx, argv, nil)
}

// RunWithInput implements Runner.
func (r *ExecRunner) RunWithInput(ctx context.Context, stdin []byte, args ...string) (string, error) {
	if err := r.ensureToken(ctx); err != nil {
		return "", err
	}
	argv := append([]string{
		r.Cfg.AdminCLIPath,
		"--cfg", r.Cfg.ConfigPath,
		"--config.cluster_id=" + r.Cfg.ClusterID,
		"--config.user_info.token=" + r.token,
	}, args...)
	return r.Exec(ctx, argv, stdin)
}

// Exec implements Runner.
func (r *ExecRunner) Exec(ctx context.Context, argv []string, stdin []byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.Cfg.Timeout)
	defer cancel()

	req := r.Client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(r.Cfg.PodName).
		Namespace(r.Cfg.Namespace).
		SubResource("exec").
		VersionedParams(&corev1.PodExecOptions{
			Container: r.Cfg.Container,
			Command:   argv,
			Stdin:     len(stdin) > 0,
			Stdout:    true,
			Stderr:    true,
		}, scheme.ParameterCodec)

	exec, err := remotecommand.NewSPDYExecutor(r.RESTConfig, "POST", req.URL())
	if err != nil {
		return "", fmt.Errorf("build executor: %w", err)
	}

	var stdout, stderr bytes.Buffer
	stream := remotecommand.StreamOptions{Stdout: &stdout, Stderr: &stderr}
	if len(stdin) > 0 {
		stream.Stdin = bytes.NewReader(stdin)
	}
	if err := exec.StreamWithContext(ctx, stream); err != nil {
		return stdout.String(), fmt.Errorf("%s: %w: %s", argv[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
