# Operating Lookout

## Install

Build the monitor and binary as shown in the README on the target host.
Use a trusted checkout. The host requires Linux, Docker Engine and Docker
Compose with support for `up --wait`. Install Cosign for signed mode.

As administrator, install the host commands and record the local immutable
monitor image ID. Use the same Docker daemon for building and running.

```sh
install -d -m 0755 /etc/lookout
install -d -m 0700 /var/lib/lookout
install -m 0755 lookout examples/lookout-run /usr/local/bin/
install -m 0600 examples/policy.json /etc/lookout/policy.json
docker image inspect -f '{{.Id}}' lookout:local >/etc/lookout/monitor.id
```

Edit the policy to match your project before running `lookout-run plan`.
Plan inspects Docker and compares digests without starting cooldowns,
pulling service images, executing probes or verifying signatures. Review
the result, then run `lookout-run apply`. Monitor policies remain read-only
towards services even during apply. To schedule the job on systems with cron,
add this line to the administrator's crontab and collect exit statuses.

```cron
17 3 * * * /usr/local/bin/lookout-run apply
```

Do not allow another updater or Compose deployment to manage the same
services concurrently. Disable Watchtower for the project before cutover.
Rebuild and reinstall Lookout itself explicitly.

## Policy

Use a JSON array with unique Compose service names. Each entry requires
`name`, `project`, absolute Compose `file` and fully qualified tagged
`image`. Use `docker.io/library/nginx:stable` for `nginx:stable`.
The registry must support anonymous HTTPS manifest HEAD requests.
Lookout compares top-level SHA-256 digests, including multi-platform
indexes. Docker selects the native image.

| Mode | Authorization |
| --- | --- |
| `monitor` (default) | Report differences only |
| `approved` | Require an exact `approved` digest from a trusted source, including the `sha256:` prefix |
| `signed` | Set `identity` and `issuer` to the exact expected Cosign certificate identity and OIDC issuer. The host independently resolves the tag and verifies the candidate by digest |

Set `cooldown` in seconds from first eligible observation during apply
(default zero, maximum one year). Signed mode verifies before starting
a cooldown and again before deployment. A policy or eligible digest change
restarts the timer. Cooldown cannot prove continuous tag history.

Set `timeout` in seconds for each Docker inspection or deployment phase
(default 120, range 1–3600). Provide a Docker health check or an absolute
`probe` executable that returns zero for a healthy deployment. The probe
receives no arguments and runs as the host operator after Compose waits.
It must work for both versions. Use an independent probe for critical
services. A health check supplied by the image can lie.

Use one running replica per entry. Omit services with a false
`com.centurylinklabs.watchtower.enable`, `com.nickfedor.watchtower.enable`
or `lookout.enable` label. An explicitly listed excluded service fails
closed. Existing pins, local builds without registry digests and ambiguous
digest matches may need separate management. Monitor mode accepts any matching
repository digest for the running image. Deployment requires an unambiguous
rollback digest. A missing Compose tag matches only an explicit `latest` policy.

## Results and recovery

The monitor emits a complete JSON batch on stdout and progress on stderr.
Plan and apply require exactly one candidate per policy entry. Services
run sequentially in policy order. A failure stops the batch and leaves
earlier successful updates intact. Inspect `lookout.prom` in the state
directory for per-service status and run success. Export only this file
to a node exporter textfile directory. Alert on missing or stale results,
a failed run and quarantined services. Errors before batch processing can
leave the previous file in place.

Apply journals the prior digest before changing a service and checks the
running digest after recreation. On failure it attempts to restore the
previous image, preferring a local copy. A successful rollback records
the most recently failed digest for that service and blocks another attempt
with it. Prefer a corrected release. If rollback fails or the process dies
during deployment, inspect the service and run with the original policy:

```sh
cd /etc/lookout
lookout recover policy.json /var/lib/lookout
```

Recovery can recreate a stopped or missing container. It uses the same
Compose file and probe. Keep configuration and previous images intact.
Do not prune images during a deployment. Recovery restores the image only.
Back up data independently and keep irreversible migrations out of automatic
updates. Digest overrides are passed via stdin. A later ordinary Compose
recreation can restore the original tag. Reconcile approved versions in
your configuration management system before redeployment.

## Publish the monitor

The manual GitHub Actions workflow **Publish Docker Hub monitor** runs on
`main`. Create the public Docker Hub repository `anarkiwi/lookout` and
store a write-capable token in the repository Actions secret
`DOCKERHUB_TOKEN`. Set the Actions secret `DOCKER_USERNAME` if
the token owner differs from `anarkiwi`. Use a fresh X.Y.Z version.
The workflow tests the release, pushes amd64 and arm64 variants with
version and full commit SHA tags, then records the index digest in the
run summary. It leaves `latest` untouched.

Pull the reviewed digest with `docker pull anarkiwi/lookout@sha256:…`
and use that exact reference in the image ID recording step. Build the host
binary from the matching commit. Never mount the socket into the monitor.
