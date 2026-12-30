# Lookout

A Linux Compose updater with a socket-free registry monitor and a separate
host command for inspection, policy enforcement and recovery. The default
policy only reports changes. Supports amd64 and arm64.

## Try the monitor

```sh
docker build -t lookout:local .
docker build --target binary --output . .
./lookout targets examples/policy.json |
  docker run --rm -i --read-only --cap-drop ALL lookout:local
```

## Test

```sh
docker build --target test .
sh tests/compose.sh
```

The integration test needs the host binary and Docker Compose. It creates
and removes an isolated BusyBox service.

See [installation and policy](docs/operations.md) and
[security boundaries](docs/security.md). Licensed under [Apache 2.0](LICENSE).
