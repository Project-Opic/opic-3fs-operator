# Design

## 1. Scope split

Two repositories, one boundary: **day-0/1 vs day-2**.

| | `opic-3fs` | `opic-3fs-operator` |
|---|---|---|
| Owns | source baseline, patches, image builds, Helm chart, manifests, install docs, acceptance/drift scripts | day-2 control loop, CRDs, RBAC, operator image |
| Changes at | upstream sync / new image tag | per-cluster operational events |
| Language | C++/Rust + Helm/bash | Go |

The contract that keeps them from drifting:

1. The operator does not create, delete or template mgmtd/meta/storage/fuse
   workloads. Helm remains the single owner of desired state.
2. Every cluster mutation goes through `admin_cli` in the chart's `admin-cli`
   pod. No direct FDB access, no hostPath writes, no sidecar injection.
3. Image names are `<imagePrefix>/3fs-<component>:<tag>` exactly as the chart
   renders them; tags are defined by `opic-3fs` (`OPIC-BUILD.md`) and are
   immutable.
4. Chain placement stays in `opic-3fs/deploy/data_placement`. The operator
   transports a CSV, it does not decide placement.
5. The CRD API group is `storage.opic.io/v1alpha1`, independent from
   `threefs.aliyun.com`.

## 2. Why not a single repository

- **Release cadence**: controller-runtime/client-go track Kubernetes every few
  months; 3FS tracks upstream C++ commits. Coupling them would force a C++
  rebuild for a one-line RBAC change.
- **Privilege boundary**: the operator needs cluster-scope reads, `pods/exec`
  and workload updates. Keeping that RBAC out of the storage build pipeline makes
  it reviewable on its own.
- **Licensing**: `opic-3fs` inherits the upstream MIT license; this repository is
  Apache-2.0 with an explicit NOTICE about prior art.
- **Artifacts**: six C++ images plus a Go binary do not belong in one pipeline.

## 3. Domain model

```
ThreeFSCluster 1 ──── n ThreeFSUpgrade
        │
        └──────────── n ThreeFSStorageReplacement
```

All three CRs are namespaced and live in the 3FS namespace. `clusterRef` is a
name, not a UID: it is resolved on every reconcile, and a vanished cluster fails
the child CR with a clear message rather than deleting it.

### ThreeFSCluster

Read-only. `status` fields are derived from three admin_cli calls per probe:

- `list-nodes` → node id/type/state/hostname/version; `version` is uniform only
  when every node reports the same `ReleaseVersion` (otherwise empty).
- `list-targets` → total / serving / uptodate / offline counters.
- `list-chains` → chain count.

Phase:

| Phase | Meaning |
|---|---|
| `Ready` | probe OK, all nodes connected, all targets `SERVING+UPTODATE` |
| `Degraded` | probe OK, but nodes or targets are unhealthy |
| `Error` | probe failed (admin-cli pod missing, token unreadable, mgmtd down) |
| `Unknown` | initial state before the first probe |

A probe failure is **not** returned as a reconcile error: that would hot-loop on
an operational fact. Instead it is recorded in status and requeued on
`spec.probeIntervalSeconds`.

### ThreeFSUpgrade

State machine:

```
Pending ──(health gate)──> Rolling ──(all batches)──> Verifying ──> Succeeded
   │                           │
   └── blocked (requeue)       └──> Failed (terminal)
```

Per-component status is a snapshot plus progress:

```yaml
status:
  phase: Rolling
  currentComponent: meta
  currentBatch: 1
  components:
    mgmtd:   {state: Done,    fromVersion: oe-487d710, targetTag: oe-aaaaaaa, ...}
    meta:    {state: Rolling, fromVersion: oe-487d710, targetTag: oe-aaaaaaa,
              totalPods: 3, updatedPods: 1,
              batches: [{pods: [meta-3fs-2], done: true, ...},
                        {pods: [meta-3fs-1]},
                        {pods: [meta-3fs-0]}]}
```

**Batch mechanics.** For StatefulSets the operator changes the pod template image
and `updateStrategy.rollingUpdate.partition` in a single API update. A partition
of `total - batchSize` lets only the highest ordinals roll; after each batch is
Ready on the new tag the partition drops. This avoids deleting pods (which would
also bypass the chart's PDB/anti-affinity reasoning) and gives an auditable
sequence. For DaemonSets there is no partition primitive, so the operator patches
the image once and waits for convergence; this is documented as a single logical
batch.

**Why health-gate only before the roll.** While mgmtd rolls, target state flaps
and `admin_cli` may be temporarily unreachable. Re-checking “all targets healthy”
between every batch would deadlock the upgrade. Health is therefore gated at
`Pending` and verified again at `Verifying`.

**Terminal states.** `Succeeded`/`Failed` are final. A new tag or a retry means a
new `ThreeFSUpgrade` object; this keeps the status a historical record rather than
a mutable cursor.

### ThreeFSStorageReplacement

```
Pending
  → Validating                 (freeze plan, check survivability)
  → UploadingChainTable        (optional)
  → CreatingTargets
  → WaitingNewTargets          (poll: SERVING+UPTODATE)
  → Offlining
  → WaitingOffline             (poll: PublicState == OFFLINE)
  → Removing
  → Unregistering
  → Succeeded
```

One phase per reconcile; every phase writes status before requeueing. That makes
destructive operations idempotent:

- `offline-target` is skipped when the target is already in
  `status.offlinedTargets` or already `OFFLINE` live.
- `remove-target` is skipped when the target id is gone from `list-targets`.
- `unregister-node` is the last step; if `spec.oldNodeType` is empty the node is
  intentionally left registered.

The plan is frozen in `status.plannedTargets` / `status.plannedChains` during
Validating. Recomputing it later would mis-describe the operation after the first
target is offline, so spec edits during an in-flight replacement are rejected.

Safety checks (`internal/plan`):

1. old ≠ new node id;
2. at least one target selected (explicit list or discovery by `nodeId`);
3. every selected target exists and belongs to the old node;
4. for each affected chain, at least one **other** target is
   `SERVING+UPTODATE`; otherwise refuse unless `allowDegradedChains: true`
   (which records a warning);
5. new target ids are unique, unpublished, and reference an existing chain.

Rule 4 is re-evaluated against the live view immediately before `offline-target`,
because a replica can degrade between Validating and Offlining.

## 4. admin_cli boundary

`internal/admincli` is intentionally small and boring:

- **Pure builders** (`commands.go`) for the six operations we allow:
  `list-*`, `offline-target`, `remove-target`, `create-target`,
  `register/unregister-node`, `upload-chains`, `dump-chain-table`.
- **Parsers** (`parse.go`) written against captured real output, including the
  `0(UPTODATE)` config-version column and the `id(STATE-STATE)` chain targets.
- **Runner** (`admincli.go`) with three methods: `Run`, `RunWithInput`, `Exec`.
  Controllers depend on the interface; tests inject a fake.

The root token is read from `spec.adminCLI.tokenSecretName` at first use and kept
in memory for the process lifetime. It is never written to status, logs or the
CRD. `--config.user_info.token` is passed on the command line, matching the
runbook.

`Exec` exists only for writing the chain-table CSV into `/tmp` inside the
admin-cli pod (`sh -c 'cat > /tmp/opic-chain-table.csv'`). No other shell use is
permitted by design.

## 5. Failure handling

| Failure | Behaviour |
|---|---|
| admin-cli pod missing / exec fails | Cluster phase `Error`, requeue on probe interval. Upgrade blocked while `Pending`; keeps rolling if already `Rolling` (pods may be mid-roll). |
| selectors match 0 or >1 workloads | `Failed` with the selector in the message — a spec bug, not a transient error. |
| component missing from `spec.components` | `Failed` before any mutation. |
| batch never becomes Ready | requeue every 10s, status keeps `currentComponent/currentBatch`; operator does not give up silently. |
| spec edited mid-replacement | `Failed` with both generations named; no destructive command runs. |
| chain table ConfigMap missing key | `Failed` before `upload-chains`. |
| `upload-chains` partially applied | Retried on the next reconcile; the CSV is rewritten first, upload is idempotent at the mgmtd level. |

## 6. RBAC

Generated from `+kubebuilder:rbac` markers:

- `threefsclusters|upgrades|storagereplacements` + `/status`
- `pods` get/list/watch; `pods/exec` create (admin_cli)
- `secrets` get (root token)
- `configmaps` get/list/watch (chain table)
- `statefulsets`, `daemonsets` get/list/watch/update (upgrade only)
- `leases` (leader election)

No pod create/delete, no namespace-wide write, no node access.

## 7. Testing

- `internal/plan`: table tests for survivability, discovery, batching,
  partition math, pod ordinal ordering.
- `internal/admincli`: parsers against captured live output; command builders
  asserted flag-by-flag.
- `internal/controller`: fake Kubernetes client + scripted runner. The upgrade
  test plays the StatefulSet controller (pods at `ordinal >= partition` adopt the
  new image) and asserts the partition sequence and final status. The replacement
  test drives the full happy path, a dry run, a refusal, an unknown spare node,
  and a chain-table upload + target creation.

`make test` runs gofmt, vet and the suite; CI regenerates deepcopy/CRD/RBAC and
fails on drift.
