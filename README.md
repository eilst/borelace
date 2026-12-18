# Borelace

[![CI](https://github.com/eilst/borelace/actions/workflows/ci.yml/badge.svg)](https://github.com/eilst/borelace/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

Expose one HTTP endpoint on your laptop through a Kubernetes cluster you control. Give a webhook provider a temporary URL, inspect the request in your own handler, and press Ctrl+C when you're done.

```text
Webhook sender ── HTTPS ──▶ wildcard ingress ──▶ relay
                                                 ▲
                                        outbound WSS
                                                 │
                         127.0.0.1:31233 ◀── borelace
```

One CLI binary, one namespaced operator with an embedded relay, and one shared wildcard ingress. The operator expires orphaned routes using Kubernetes timestamps. Each tunnel gets an independent hostname, path and connection credential. There is no hosted control plane or external database.

**Alpha.** Designed for trusted development teams and small HTTP payloads. The relay can read request contents. Use an isolated domain, review the [trust model](SECURITY.md), and keep sensitive services off the exposed port.

[Install a signed release](docs/releases.md) or build from source with the walkthrough below.

## Try a private tunnel

You need a Kubernetes cluster, kubectl and Helm. To build the sample and CLI from this checkout, install Go 1.26 or later and Make. The local walkthrough needs neither DNS nor an ingress controller.

```sh
git clone https://github.com/eilst/borelace.git
cd borelace
make build
helm install borelace charts/borelace --namespace borelace --create-namespace \
  --set domain=tunnels.example.com --wait
```

If the release image is unavailable or you want to test your own build, use the [local image instructions](docs/operations.md#local-image) before installing.

In one terminal, start the local echo handler.

```sh
go run ./examples/echo
```

In a second terminal, connect to the relay over Kubernetes.

```sh
kubectl -n borelace port-forward service/borelace 8080:80
```

In a third terminal, start a tunnel. Place all flags before the port.

```sh
bin/borelace http --relay-port 8080 --path /event --ttl 10m 31233
```

The CLI prints a URL and the path of a temporary token file. In another terminal, set the two values below using that output. In port-forward mode the URL supplies the routing hostname. Send the request to the local port.

```sh
url=https://http-example.tunnels.example.com/event
token_file=/path/from/cli
host=$(printf '%s' "$url" | cut -d/ -f3)
printf 'X-Borelace-Token: %s\n' "$(cat "$token_file")" | \
  curl -fsS -H @- -H "Host: $host" --data-binary 'hello' http://127.0.0.1:8080/event
```

Expect `hello`. Omitting the token returns 401. Changing the path returns 404. Stop the CLI with Ctrl+C and check `kubectl -n borelace get tunnels.borelace.io`. The CLI deletes its own lease and generated token file. If it crashes, Kubernetes still expires the lease. Remove any leftover token file yourself.

## Receive real webhooks

Configure wildcard DNS and HTTPS using [the ingress guide](docs/operations.md#https). With ingress enabled, omit `--relay-port` and use the printed URL directly.

```sh
bin/borelace http --name reviews --path /hooks/review --ttl 20m 8080
```

A sender that supports custom headers should send the file contents, without the trailing newline, in `X-Borelace-Token`. For providers that cannot set a header, the administrator must first enable `allowPublic`. The developer must then explicitly request public access.

```sh
bin/borelace http --public --path /hooks/review --ttl 10m 8080
```

Verify the provider signature over the raw body in your handler. Anyone who can reach a public URL can submit requests.

## Scope

| Capability | Default |
| --- | --- |
| Local destination | IPv4 loopback, one port, one exact path |
| Methods | GET, HEAD, POST |
| Access | Token required, public mode disabled |
| Duration | 1 hour, administrator maximum 4 hours, hard maximum 24 hours |
| Payloads | 2 MiB request, 4 MiB response, buffered |
| Concurrency | 8 exchanges per tunnel, 16 per relay |
| Rate | 10 requests per second per tunnel, burst 20 |
| Transport | HTTP over multiplexed streams on an outbound WebSocket |
| Recovery | Client reconnects with bounded backoff while the lease is valid |

Borelace does not forward arbitrary TCP, upgrades, streaming responses, cookies set by the upstream or browser sessions. It never retries webhook requests. Use a separate namespace and DNS suffix for each trust boundary.

[Operating guide](docs/operations.md) · [Architecture](docs/architecture.md) · [Security](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Releases](https://github.com/eilst/borelace/releases)
