# ICMP monitors in the container

ICMP checks (ping) need a socket that normal processes are not allowed to open by default. Pulsequorum supports two modes (requirements specification FA-CHK-31):

| Mode | Socket | Requirement |
|-------|--------|---------------|
| `unprivileged` (recommended) | UDP ICMP socket | The process's group is in `net.ipv4.ping_group_range` |
| `privileged` | Raw socket | Effective capability `CAP_NET_RAW` |

Set via `ICMP_MODE` (`auto` | `unprivileged` | `privileged` | `off`, default `auto`). At startup the node pings `127.0.0.1` and logs the usable mode (`ICMP mode`). With `auto`, `unprivileged` is tried first, then `privileged`. If neither works, the node logs a warning; ICMP monitors are then not assigned to it (capability `icmp`, from phase 2), and on a single node they report DOWN with a reference to this document.

The image runs as `nonroot` (UID/GID 65532). That is why **`unprivileged` is the recommended mode**: `NET_RAW` only helps a non-root process if the capability is also effective, which it is not in the distroless image without file capabilities.

## Docker / Docker Compose

```yaml
services:
  uptime:
    image: ghcr.io/joinsider/pulsequorum:0.0
    sysctls:
      net.ipv4.ping_group_range: "65532 65532"
```

`ping_group_range` is a namespace sysctl and can be set per container without additional privileges. Current Docker versions already set an open range for containers (`0 2147483647`); the explicit setting makes the configuration independent of that.

## Podman (also rootless)

```bash
podman run --sysctl net.ipv4.ping_group_range="65532 65532" ghcr.io/joinsider/pulsequorum:0.0
```

Podman sets `net.ipv4.ping_group_range=0 0` by default (group 0 only). Without the option, `unprivileged` therefore does not work with the `nonroot` image. To make the value permanent, store it in `containers.conf` under `default_sysctls`.

## Kubernetes

```yaml
spec:
  securityContext:
    sysctls:
      - name: net.ipv4.ping_group_range
        value: "65532 65532"
```

`net.ipv4.ping_group_range` is one of the "safe" sysctls and does not require any allowlisting on the kubelet.

## Verification

In the log after startup:

```
level=INFO msg="ICMP mode" mode=unprivileged
```

or, if there are problems, a warning `ICMP checks are unavailable on this node` with the cause for each mode.

> Note: The details on the Docker, Podman and Kubernetes defaults come from research (requirements specification PF-17) and have not yet been verified in practice in all three environments in the project (AP-1.5).
