# Roadmap

## v0.1 — current (v1alpha1)

- [x] `ThreeFSCluster`: probe + status (nodes, targets, chains, version,
      conditions), requeue on interval, no mutations.
- [x] `ThreeFSUpgrade`: ordered component roll, StatefulSet partition batching,
      DaemonSet single-batch, health gate, per-component version/progress,
      verification, terminal states.
- [x] `ThreeFSStorageReplacement`: validate → upload chain table → create targets
      → wait new healthy → offline → wait OFFLINE → remove → unregister, with a
      frozen plan, dry run and per-step audit.
- [x] admin_cli boundary with pure command builders and captured-output parsers.
- [x] Unit tests for plan, parsers and both state machines.
- [x] RBAC, kustomize deployment, CI (test + generated-code drift).

**Validated on 157 (2026-11-17, v0.1.1)**: `ThreeFSCluster/3fs` reported `Ready`
with 96 targets / 48 chains / `250228-dev-1-999999-487d710d` and all three
conditions True; a `ThreeFSUpgrade` pointed at the tag the cluster already ran
returned `Succeeded` without touching pod UIDs or StatefulSet generations. A real
tag change and a storage replacement are still untested against a live cluster
(no spare node, no second tag), so treat those paths as code-complete, not
field-proven.

## v0.2 — operations polish

- [ ] **Events**: emit Kubernetes Events for phase transitions and each batch
      (`Normal UpgradeBatchComplete`, `Warning ChainWouldLoseReplica`) so
      `kubectl describe` is enough for L1.
- [ ] **Metrics**: `opic_threefs_targets{state}`, `opic_threefs_upgrade_batch`,
      `opic_threefs_replacement_phase`; wire an example PrometheusRule for
      “target unhealthy > N minutes”.
- [ ] **Alerting contract**: publish the exact metric names to `opic-3fs` so the
      handbook's monitoring section can reference them instead of raw
      `list-targets` greps.
- [ ] **Replacement timeout**: `spec.stepTimeoutSeconds` per polling phase, with
      `Blocked` instead of waiting forever on a target that never syncs.
- [ ] **Upgrade resume after edit**: allow changing `imageTag` when the previous
      roll is `Succeeded` by starting a new internal generation, instead of
      requiring a new CR.

## v0.3 — deeper day-2

- [ ] **Pre-flight integration**: optionally call `check-config-drift.py`'s
      logic (port to Go or run as a Job) before a roll, and refuse when the
      chart has keys the target image rejects.
- [ ] **Target-level drain tooling**: wrap `set-preferred-target-order` /
      `rotate-lastsrv` so a replacement can drain reads before offlining.
- [ ] **Multi-cluster**: one operator watching several `ThreeFSCluster` objects
      across namespaces (already supported) with per-cluster concurrency limits.
- [ ] **Chain table validation**: compare the uploaded CSV against
      `deploy/data_placement` invariants (RF, stripe, per-node target count)
      before applying.

## Deferred — fuse sidecar injection

Not planned for v1alpha1. The chart's fuse DaemonSet already covers the
“everything mounts `/mnt/3fs`” case, and mounting per-Pod introduces:

- a mutating webhook (new failure domain in the Pod admission path);
- fuse process lifecycle tied to the business Pod (unmount/remount races);
- per-Pod RDMA device and hugepage accounting;
- a second place that must know the cluster's mgmtd addresses.

Revisit only when a workload needs **per-Pod mount options or isolation** that a
node-level DaemonSet cannot express. The design would be a separate
`ThreeFSMount` CRD plus an opt-in webhook, not a change to the existing three.
