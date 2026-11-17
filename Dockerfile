# syntax=docker/dockerfile:1

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=v0.1.1
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/manager ./cmd/manager

# Distroless has no shell and no package manager, which is all a static Go
# manager needs. For air-gapped build hosts that cannot reach gcr.io, use the
# scratch variant in docs/build.md.
FROM gcr.io/distroless/static:nonroot
ARG VERSION=v0.1.1
LABEL org.opencontainers.image.title="opic-3fs-operator" \
      org.opencontainers.image.description="OPIC 3FS day-2 operator (storage.opic.io/v1alpha1)" \
      org.opencontainers.image.source="https://github.com/Project-Opic/opic-3fs-operator" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}"
WORKDIR /
COPY --from=build /out/manager /manager
USER 65532:65532
ENTRYPOINT ["/manager"]
