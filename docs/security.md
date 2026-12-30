# Trust boundaries

The monitor image runs as UID 65532. Give it only service names and image
references on stdin. It needs registry egress. It receives no Docker socket,
bind mounts, credentials or writable filesystem in the supplied runner.

The administrator invokes the host command with fixed arguments. Treat
the binary, runner, Docker CLI and plugins, Cosign, policy, Compose file,
includes, environment files, executable probes, state directory and their
parent paths as privileged configuration. Keep them under administrator
control. Use a trusted working directory and environment. Never delegate
arbitrary command arguments via sudo. Docker access is host administration
authority. There is no listening management service.

The monitor can propose only service names and digests. A compromised
monitor can delay updates or give false reports. For approved mode it
can request any currently approved digest, even if the tag has moved.
For signed mode the host also contacts the registry and signature services.
A valid signature authorizes a publisher, including older signed images
if the publisher moves a tag back. For strict release selection use approval.

Lookout applies the trusted Compose definition with a single image override.
Unapplied Compose edits can also take effect. Review drift before enabling
updates. The helper does not sandbox the service itself. Limit service
capabilities, host mounts and network access. Avoid automatic updates for
privileged services, databases, or services requiring coordinated failover.
The state directory lock covers Lookout processes sharing that directory.
It cannot serialize external Docker operations.
