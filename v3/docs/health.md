# Engine liveness

`filebridge health --listen 127.0.0.1:17331` exits successfully only when the local engine returns a bounded valid `status: ok` health response. It produces no output on success and a fixed error on failure. The default is `127.0.0.1:17331`; pass the actual container-local port explicitly when it differs.

This command has its own parser and ignores deployment environment settings. It reads no state directory, encryption key, management token or browser profile, and does not initialize an installation. The target must be a numeric loopback IP and a port from 1 to 65535. Names, wildcard addresses, paths and remote targets are refused. Requests carry no bearer or cookies, use no environment proxy, never follow redirects, and finish within three seconds or earlier context cancellation.

The public `/api/v1/health` endpoint remains subject to the normal Host policy. A loopback request from the same container needs no management token, even when a public HTTPS origin is configured. The result describes the HTTP engine process only. It does not establish destination availability, browser-worker readiness, provider sign-in, download correctness or deployment safety. A Docker unhealthy state alone neither restarts the container nor grants authority to repair anything.

The deployment compose healthcheck can execute `/usr/local/bin/filebridge health --listen 127.0.0.1:17331` directly without curl or a shell. Allow a stop grace period sufficient for HTTP shutdown and engine cancellation; the deployment draft uses 60 seconds. No container runtime or real host behavior has been verified by the local HTTP fixtures.
