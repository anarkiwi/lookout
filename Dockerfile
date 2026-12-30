FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS source
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./

FROM source AS test
RUN test -z "$(gofmt -l *.go)" && go vet ./... && go test -coverprofile=coverage.out ./... && \
    go tool cover -func coverage.out | awk '/^total:/ {print; ok = ($3 + 0 > 85)} END {exit !ok}'

FROM source AS build
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /lookout .

FROM scratch AS binary
COPY --from=build /lookout /lookout

FROM binary AS monitor
LABEL org.opencontainers.image.title="Lookout" \
      org.opencontainers.image.description="Socket-free OCI registry monitor for policy-controlled Docker Compose updates" \
      org.opencontainers.image.source="https://github.com/anarkiwi/lookout" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=source /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
USER 65532:65532
ENTRYPOINT ["/lookout","monitor"]
