FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS source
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
COPY --from=source /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
USER 65532:65532
ENTRYPOINT ["/lookout","monitor"]
