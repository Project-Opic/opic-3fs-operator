# Build and release

The manager is a static Go binary. The image is only that binary plus two OCI
metadata labels, so the build has two variants:

| Variant | Base image | Use when |
|---|---|---|
| distroless | `gcr.io/distroless/static:nonroot` | build host can reach `gcr.io` |
| scratch | `scratch` | build host is air-gapped (OPIC 157 cannot reach `gcr.io`) |

Both run as UID/GID 65532, use `readOnlyRootFilesystem`, and contain no shell.
That is intentional: the operator never shells out locally — every 3FS command is
exec'd inside the chart's `admin-cli` pod.

## Version pinning

`config/manager/manager.yaml` and `config/default/kustomization.yaml` pin the
image tag (currently `v0.1.1`). Bump both in the same commit as the release, so
`kubectl apply -k config/default` never silently pulls `latest`.

## Standard build (distroless)

```bash
make docker-build IMG=registry.opic-dev.ccoe.vip:18700/opic/3fs-operator:v0.1.1
make docker-push  IMG=registry.opic-dev.ccoe.vip:18700/opic/3fs-operator:v0.1.1
```

`make docker-build` passes the repo `Dockerfile`, which compiles inside
`golang:1.26`. `VERSION` defaults to `v0.1.1`; override it for other tags:

```bash
docker build --build-arg VERSION=v0.1.2 -t .../3fs-operator:v0.1.2 .
```

## Offline build (scratch)

Cross-compile locally, copy the binary to the build host, then wrap it:

```bash
# on a machine with Go
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" \
  -o bin/manager-linux-amd64 ./cmd/manager
```

```dockerfile
# Dockerfile.scratch
FROM scratch
LABEL org.opencontainers.image.title="opic-3fs-operator" \
      org.opencontainers.image.source="https://github.com/Project-Opic/opic-3fs-operator" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="v0.1.1"
WORKDIR /
COPY manager /manager
USER 65532:65532
ENTRYPOINT ["/manager"]
```

```bash
mkdir -p ctx && cp bin/manager-linux-amd64 ctx/manager && cp Dockerfile.scratch ctx/Dockerfile
cd ctx && docker build -t registry.opic-dev.ccoe.vip:18700/opic/3fs-operator:v0.1.1 .
docker push registry.opic-dev.ccoe.vip:18700/opic/3fs-operator:v0.1.1
```

No `# syntax=` line and no base pull: `FROM scratch` needs no network. Verify the
binary is static before shipping:

```bash
file ctx/manager   # ELF 64-bit LSB executable, x86-64, statically linked
```

## Deploy and smoke test

```bash
kubectl apply -k config/default
kubectl -n opic-system rollout status deploy/opic-3fs-operator
kubectl -n opic-system logs deploy/opic-3fs-operator --tail=20

kubectl apply -f config/samples/storage_v1alpha1_threefscluster.yaml
kubectl -n 3fs get tfsc 3fs -o wide
```

Expected: `PHASE=Ready`, `VERSION` equals the 3FS `ReleaseVersion`, `TARGETS` /
`CHAINS` match the deployed chart, and the three Conditions are `True`.

A no-op upgrade validates the state machine without touching pods. Point the CR
at the tag the cluster already runs:

```bash
kubectl apply -f config/samples/storage_v1alpha1_threefsupgrade.yaml   # imageTag: oe-<sha7>
kubectl -n 3fs get tfsu roll-oe-487d710 -o wide
# PHASE=Succeeded; every batch Done; pod UIDs and partitions unchanged
```

## Release checklist

1. `go build ./... && go vet ./... && go test ./...` green.
2. `make generate manifests` produces no diff (commit generated CRDs).
3. Bump `VERSION` in `Dockerfile`, the pinned tag in `config/manager/manager.yaml`
   and `config/default/kustomization.yaml`, plus the install commands in `README.md`.
4. Build, push, deploy, and re-run the `ThreeFSCluster` probe and no-op upgrade.
5. Tag the repository (`git tag v0.1.1`) only after the smoke test passes.
