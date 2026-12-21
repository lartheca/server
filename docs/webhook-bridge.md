# Experimental local webhook bridge

`server-go/cmd/lartheca-webhook` is an opt-in, separate process. It accepts
local Sonarr/Radarr-style lifecycle events and requests an operator library
scan. It is not started by the server or Docker image and does not alter
existing configuration.

## Scope and setup

Build from `server-go` with `go build -o /tmp/lartheca-webhook ./cmd/lartheca-webhook`.
Supply a private regular token file (mode 0600, 32–256 printable ASCII
characters, no spaces) containing a strong random secret. This component
does not create or rotate it. Choose existing library IDs explicitly, e.g.:

```sh
/tmp/lartheca-webhook -socket /run/lartheca/api.sock.operator \
  -token-file /path/to/private-token -radarr-library MOVIES_ID \
  -sonarr-library SERIES_ID
```

Replace all placeholders. The operator socket is `LARTHECA_API_SOCKET` with
`.operator` appended; its permissions must allow this process to connect.
Socket access is operator-level authority: do not expose or share it broadly.
The existing operator scan supports enabled, unrestricted video movie/series
libraries with configured paths. Restricted libraries are not supported.

The listener defaults to `127.0.0.1:9191` and accepts loopback IPs only.
A sender must share that network namespace and send POST JSON to `/radarr`
or `/sonarr`, with exactly one `X-Lartheca-Webhook-Token` header containing
the file's secret. `127.0.0.1` in a separate container is not the bridge.
This prototype has no TLS and must not be exposed to a network. Direct
compatibility with a particular Sonarr/Radarr version and its custom-header
support has not yet been verified; use only a sender that supplies the header.

## Delivery and limitations

`Test` returns 204 without scanning. `Download`, `Rename`,
`MovieFileDelete`, `EpisodeFileDelete`, `MovieDelete`, and `SeriesDelete`
enqueue the configured library; other events are ignored. Payload paths and
IDs are not trusted. 202 means accepted in memory, not scan completed.
Multiple events coalesce per library, including one additional pass if an
event arrives during a scan. Failures and partial reports retry every 30s
while the bridge runs; inspect its logs. Pending work is lost on restart,
so a manual scan is needed to reconcile missed events. Validate with a real
import and check the resulting catalogue; a Test event alone proves no scan.

The operator scan does not perform the authenticated client scan's metadata
association or acquisition reconciliation. This bridge does not push
updates to clients, report byte-level progress, or implement URL/LAN client
discovery. Sonarr/Radarr lifecycle notifications are not a byte-progress
stream. Those pieces need a separate authenticated live-event transport and
source-specific progress integration; existing client polling remains.
