# Borelace

[![CI](https://github.com/eilst/borelace/actions/workflows/ci.yml/badge.svg)](https://github.com/eilst/borelace/actions/workflows/ci.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)

Give one HTTP endpoint a temporary public URL through a Kubernetes cluster you control. Run the client on a laptop, in a container, in a CI job or beside a coding agent. It forwards to any address it can reach, such as a local port, another container or a private service. Stop the client and the URL is gone.

```text
Webhook sender ── HTTPS ──▶ wildcard ingress ──▶ relay
                                                 ▲
                                        outbound WSS
                                                 │
            127.0.0.1:31233 or app:8080 ◀── borelace
```

The client only makes outbound connections, so it works behind NAT and inside sandboxes. It needs a route to the relay and either Kubernetes credentials that can create a Tunnel or a [join token](#join-without-kubernetes-credentials).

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

## Forward to another host

Pass `HOST:PORT` instead of a port to reach something other than the client's own loopback interface. Use this from a sidecar, a Compose service or a jump host.

```sh
bin/borelace http --path /hooks/review --ttl 20m app:8080
```

The destination receives requests from the internet as if they came from the client's network position. Name only a handler you would expose directly.

## Join without Kubernetes credentials

A CI job or sandbox can hold one join token in place of a kubeconfig. The administrator stores the token's digest in a Secret and names it in `join.tokenSecret`. See [join tokens](docs/operations.md#join-tokens).

```sh
export BORELACE_RELAY=tunnels.example.com
export BORELACE_JOIN_TOKEN=...   # from your CI secret store
bin/borelace http --path /hooks/review --ttl 10m 8080
```

The relay creates the lease, caps each token at a fixed number of concurrent leases, and applies the same lifetime and public access policy as for any other client. `borelace mcp` reads the same two settings.

## Run in a container

The release image carries the client at `/borelace` beside the operator. Inside the cluster it uses the pod's ServiceAccount. Elsewhere, pass a join token or mount a kubeconfig. See [containers and CI](docs/operations.md#containers-and-ci).

```sh
docker run --rm --network app-net --user "$(id -u):$(id -g)" \
  -v "$PWD/kubeconfig:/kubeconfig:ro" -e KUBECONFIG=/kubeconfig -v "$PWD/run:/run/borelace" \
  --entrypoint /borelace ghcr.io/eilst/borelace:VERSION \
  http --path /hooks/review --ttl 20m --token-file /run/borelace/token app:8080
```

## Let a coding agent open tunnels

`borelace mcp` is a Model Context Protocol server over standard input and output. You list the destinations the agent may expose and the longest lifetime. The agent can open, list and close tunnels within those limits and nothing else.

```sh
claude mcp add borelace -- borelace mcp --max-ttl 30m 3000 app:8080
```

For other clients, register the command `borelace` with the arguments `mcp --max-ttl 30m 3000`. The agent receives the URL, the expiry and the path of the caller token file. Public tunnels stay refused unless you add `--allow-public` and the operator permits them. Closing the agent session removes every tunnel it opened. See [agent access](SECURITY.md#agent-access) before enabling it.

## Scope

| Capability | Default |
| --- | --- |
| Destination | One `HOST:PORT` reachable from the client, IPv4 loopback when only a port is given, one exact path |
| Methods | GET, HEAD, POST |
| Access | Token required, public mode disabled |
| Duration | 1 hour, administrator maximum 4 hours, hard maximum 24 hours |
| Payloads | 2 MiB request, 4 MiB response, buffered |
| Concurrency | 8 exchanges per tunnel, 16 per relay |
| Rate | 10 requests per second per tunnel, burst 20 |
| Transport | HTTP over multiplexed streams on an outbound WebSocket |
| Recovery | Client reconnects with bounded backoff while the lease is valid |
| Join tokens | Disabled by default. 8 concurrent leases per token |
| Agent server | 8 open tunnels, 1 hour maximum lifetime unless `--max-ttl` changes it |

Borelace does not forward arbitrary TCP, upgrades, streaming responses, cookies set by the upstream or browser sessions. It never retries webhook requests. Use a separate namespace and DNS suffix for each trust boundary.

[Operating guide](docs/operations.md) · [Architecture](docs/architecture.md) · [Security](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Releases](https://github.com/eilst/borelace/releases)
