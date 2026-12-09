# external-dns-webhook-njalla

An [ExternalDNS](https://github.com/kubernetes-sigs/external-dns) webhook
provider for [Njalla](https://njal.la). It lets ExternalDNS manage DNS records
of domains in a Njalla account from Kubernetes resources.

Built against the ExternalDNS webhook API as of ExternalDNS v0.24.

> **Status: untested against a live Njalla account.** The API calls match
> Njalla's API documentation (checked 2026-12-09) and the logic is covered by
> unit tests against a fake API, but no record has been created with it yet.
> Run with `DRY_RUN=true` and `policy: upsert-only` first.

## How it works

The webhook runs as a sidecar in the ExternalDNS pod. ExternalDNS talks to it
over `localhost:8888`; the webhook talks to the Njalla API
(`https://njal.la/api/1/`).

- Supported record types: `A`, `AAAA`, `CNAME`, `TXT`, `MX`, `SRV`.
  ExternalDNS only manages `A`, `AAAA` and `CNAME` unless told otherwise; add
  `--managed-record-types=MX` / `SRV` (Helm: `managedRecordTypes`) to use the
  others.
- All domains in the account are managed unless `DOMAIN_FILTER` narrows them.
- TTLs are rounded **up** to one of 60, 300, 900, 3600, 10800, 21600 or 86400
  seconds. This list comes from the third-party `gonjalla` client; the API
  documentation does not list accepted TTLs, so the restriction is an
  assumption.
- MX priorities may be limited to 0, 1, 5, 10, 20, 30, 40, 50 and 60 for the
  same reason. The webhook passes the priority through unchanged.
- Changing a target edits the existing record in place instead of deleting and
  re-creating it, so the name never stops resolving during an update.

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `NJALLA_API_TOKEN` | – | Njalla API token (Settings → API). Required. |
| `NJALLA_API_TOKEN_FILE` | – | File to read the token from, as an alternative. |
| `NJALLA_DEFAULT_TTL` | `300` | TTL for records that do not request one. |
| `DOMAIN_FILTER` | all | Comma-separated domains to manage. |
| `EXCLUDE_DOMAIN_FILTER` | – | Comma-separated domains to exclude. |
| `DRY_RUN` | `false` | Log changes instead of applying them. |
| `WEBHOOK_HOST` / `WEBHOOK_PORT` | `localhost` / `8888` | Webhook API listen address. |
| `HEALTH_HOST` / `HEALTH_PORT` | `0.0.0.0` / `8080` | `/healthz` and `/readyz` listen address. |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error`. |
| `LOG_FORMAT` | `text` | `text` or `json`. |

The webhook API has no authentication. Keep `WEBHOOK_HOST` on `localhost`.

Njalla lets you restrict an API token to source IP addresses; doing so for
your cluster's egress address is a good idea, since the token can change every
record in the account.

## Deploying

With the official ExternalDNS Helm chart:

```sh
kubectl create secret generic njalla-api-token --from-literal=token=<your token>
helm repo add external-dns https://kubernetes-sigs.github.io/external-dns/
helm upgrade --install external-dns external-dns/external-dns -f deploy/values.yaml
```

See [`deploy/values.yaml`](deploy/values.yaml) for the values.

## Development

```sh
make test    # unit tests
make lint    # go vet + gofmt
make build   # bin/webhook
make docker  # container image
```

Run it locally:

```sh
NJALLA_API_TOKEN=... DRY_RUN=true go run ./cmd/webhook
curl localhost:8888/records
```

Images are published to `ghcr.io/dr00tb/external-dns-webhook-njalla` when a
`v*` tag is pushed.
