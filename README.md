# opic-3fs-operator

Day-2 automation for the OPIC 3FS storage platform. It operates clusters that the
[`opic-3fs`](https://github.com/Project-Opic/opic-3fs) Helm chart already runs; it
does **not** install 3FS, template the chart, build images or plan chain
placement.

```
opic-3fs            source baseline, images, chart, manifests, day-0/1 docs
opic-3fs-operator   day-2 control plane (this repo)
```

## What it does

| CRD | Short name | Responsibility |
|---|---|---|
| `ThreeFSCluster` | `tfsc` | Probe `admin_cli` (`list-nodes`, `list-targets`, `list-chains`) and publish a normalised view: phase, version, node states, healthy/total target counters, chain count, conditions |
| `ThreeFSUpgrade` | `tfsu` | Roll a cluster to one image tag component-by-component and batch-by-batch, gated by target health, with per-component `fromVersion` / `targetTag` / batch progress |
| `ThreeFSStorageReplacement` | `tfsr` | Replace a storage node: upload the chain table, create targets on the spare, wait for them to be healthy, offline the old targets, wait until OFFLINE, remove them, unregister the old node |

Everything is done through the chart's long-running `admin-cli` pod
(`kubectl exec admin-cli-3fs -- admin_cli …`). The operator never mounts the root
token and never runs a second 3FS client.

## What it deliberately does not do

- **No workload creation.** mgmtd/meta/storage/fuse StatefulSets and the fuse
  DaemonSet stay owned by Helm. The only workload mutation is the upgrade path:
  changing the container image and, for StatefulSets,
  `updateStrategy.rollingUpdate.partition`.
- **No chain planning.** The chain-table CSV comes from `deploy/data_placement`
  in `opic-3fs`. This operator uploads and applies it.
- **No image builds.** Tags are defined by `opic-3fs` (`OPIC-BUILD.md`); the
  operator only references `<imagePrefix>/3fs-<component>:<tag>`.
- **No fuse sidecar injection** in v1alpha1. The chart's DaemonSet is the
  supported mount path; see [docs/roadmap.md](docs/roadmap.md).

Build and release details, including the air-gapped scratch image, live in
[docs/build.md](docs/build.md).

## Install

```bash
# 1) build and push the operator image (see docs/build.md for offline builds)
make docker-build IMG=registry.opic-dev.ccoe.vip:18700/opic/3fs-operator:v0.1.1
make docker-push  IMG=registry.opic-dev.ccoe.vip:18700/opic/3fs-operator:v0.1.1

# 2) CRDs + RBAC + Deployment + namespace opic-system
make deploy
# equivalent, and the image tag is pinned to v0.1.1 in config/default:
kubectl apply -k config/default
# to run a different tag without editing the repo:
kubectl -n opic-system set image deploy/opic-3fs-operator \
  manager=registry.opic-dev.ccoe.vip:18700/opic/3fs-operator:v0.1.1

# 3) attach the operator to the running cluster
kubectl apply -f config/samples/storage_v1alpha1_threefscluster.yaml
kubectl -n 3fs get tfsc 3fs -w
```

```
NAME   PHASE   VERSION                            TARGETS   CHAINS   AGE
3fs    Ready   250228-dev-1-999999-487d710d      96        48       10s
```

The default RBAC is cluster-scoped for discovery and includes `pods/exec`
(needed by every admin_cli call) and `statefulsets`/`daemonsets` update (only
used by `ThreeFSUpgrade`). It does not grant create/delete on pods.

## Usage

### Target health and version

```bash
kubectl -n 3fs get tfsc 3fs -o jsonpath='{.status.phase}{"\n"}{.status.targets}{"\n"}'
kubectl -n 3fs describe tfsc 3fs          # Conditions: ProbeSucceeded, NodesHealthy, TargetsHealthy
```

`Phase=Degraded` is set when any target is not `SERVING+UPTODATE` or any node is
not `HEARTBEAT_CONNECTED`/`PRIMARY_MGMTD`; the exact counters live in
`status.targets`.

### Batched upgrade

```bash
kubectl apply -f config/samples/storage_v1alpha1_threefsupgrade.yaml
kubectl -n 3fs get tfsu roll-oe-487d710 -w
```

How the roll works:

1. **Gate**: refuse to start while `requireHealthyTargets` is true and any
   target is unhealthy.
2. **Order**: `mgmtd → meta → storage → fuse` unless `spec.componentOrder` says
   otherwise.
3. **Batch**, StatefulSet: patch the pod template image and
   `partition = total - batchSize` in one update, wait for the batch to be
   Ready on the new image, then lower the partition. Highest ordinal first.
4. **Batch**, DaemonSet: one logical batch (fuse); the DaemonSet controller's
   `maxUnavailable` governs disruption.
5. **Verify**: wait until every target is `SERVING+UPTODATE`, then
   `Phase=Succeeded`.

Progress is recorded per component: `fromVersion`, `targetTag`, `totalPods`,
`updatedPods`, and one `batches[]` entry per batch (`pods`, `startedAt`,
`completedAt`, `done`). Re-running the same CR (e.g. after a restart) resumes
from status; changing `spec.imageTag` after it reaches `Succeeded` requires a
new CR (the operator refuses to mutate a terminal roll).

### Storage node replacement

```bash
kubectl apply -f config/samples/storage_v1alpha1_threefsstoragereplacement.yaml
kubectl -n 3fs get tfsr replace-storage-10000 -w
```

State machine:

```
Pending → Validating → UploadingChainTable → CreatingTargets →
WaitingNewTargets → Offlining → WaitingOffline → Removing →
Unregistering → Succeeded
```

Safety rules enforced before anything destructive:

- old and new node ids must differ, and the spare must already be registered;
- every selected target must exist and belong to the old node;
- with `allowDegradedChains: false` (default), each affected chain must keep at
  least one other `SERVING+UPTODATE` target — re-checked immediately before the
  offline call;
- new target ids must not collide and must reference an existing chain.

Every phase is idempotent and recorded in `status.steps[]`, so a crash resumes
instead of repeating `offline-target`/`remove-target`. `dryRun: true` stops after
Validating and only records the plan.

## Repository layout

```
api/v1alpha1/            CRD types (group storage.opic.io)
cmd/manager/             operator entrypoint
internal/admincli/       admin_cli command builders + output parsers + exec runner
internal/plan/           pure safety/batching logic (unit-tested)
internal/controller/     the three reconcilers
config/                  CRDs, RBAC, Deployment, samples
docs/                    design, build and roadmap
```

`admincli` command builders are derived from the 3FS source
(`src/client/cli/admin/*.cc`) and were verified against a live cluster; see
`internal/admincli/commands.go` for the flag list the operator is allowed to use.

## Development

```bash
make test          # gofmt + vet + go test
make generate      # deepcopy
make manifests     # CRDs + RBAC
make build
```

Controller tests use a fake Kubernetes client and a scripted admin_cli runner;
they exercise the full upgrade state machine (including the partition sequence
`2 → 1 → 0`) and the replacement state machine against captured output shapes,
with no cluster required.

## Compatibility

- Kubernetes 1.34–1.37 (built against `k8s.io/* v0.37`, controller-runtime v0.25;
  validated server-side against the 1.36 UAT cluster).
- 3FS image tags produced by `opic-3fs` (`oe-<sha7>`, ReleaseVersion suffix
  `<sha8>`).
- The chart's `admin-cli` pod, `root-token-3fs` secret and ConfigMap names.

## License

Apache-2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
