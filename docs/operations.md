# Operating Borelace

## Local image

For a disposable kind cluster with a local Docker daemon, run these commands from the repository root.

```sh
kind create cluster --name borelace
make image
kind load docker-image borelace:dev --name borelace
helm install borelace charts/borelace -n borelace --create-namespace \
  --set domain=tunnels.example.com,image.repository=borelace,image.tag=dev --wait
```

Continue with the echo handler in the [walkthrough](../README.md#try-a-private-tunnel). Remove the disposable cluster with `kind delete cluster --name borelace`.

## HTTPS

1. Pick a dedicated DNS suffix outside the cookie scope of your applications. For example, use `tunnels.example.com` on an otherwise unused domain.
2. Point a wildcard record for `*.tunnels.example.com` at your ingress controller. Create a wildcard TLS Secret in the operator namespace. A certificate manager using DNS verification works too.
3. Use an ingress class that supports WebSocket upgrades. Preserve the original Host and path, enforce HTTPS at the edge, and set idle timeouts above 60 seconds. Disable access logging of sensitive headers and query strings. Keep port 8081 internal.
4. Review [the example values](../examples/values.yaml) and use your own class, domain and Secret. The relay listens on plaintext HTTP behind ingress. Restrict direct Service access with your cluster's networking policy and provide transport encryption inside the cluster if required.

```sh
helm upgrade --install borelace charts/borelace --namespace borelace \
  --create-namespace --values examples/values.yaml --wait
kubectl -n borelace get deployment,service,ingress
```

Keep private configuration in your own values file. The chart supports ingress annotations, image pull secrets, digest pins, resource limits, pod annotations, node selectors and tolerations. See [values.yaml](../charts/borelace/values.yaml). Keep a single replica per namespace. A second replica cannot serve connections held in the first replica's memory.

## Permissions

Installing the cluster-wide CRD requires administrator access. The operator uses a namespaced Role. Bind the chart's client Role only to trusted developers.

```sh
kubectl -n borelace create rolebinding borelace-developers \
  --role=borelace-client --group=developers
```

The CLI honors kubeconfig, `--context` and `--namespace`. The client Role grants create, get and delete for **all** Tunnel objects in its namespace. It grants no access to Secrets, pods, port-forwarding or status writes. Administrators should set a namespace quota for `count/tunnels.borelace.io`. Port-forward mode needs separate kubectl permissions.

## Join tokens

A join token lets a client create leases through the relay without any Kubernetes access. Use one for each CI system, sandbox platform or team so you can revoke them separately. Generate a token, give it to the client, and store only its SHA-256 digest in the cluster. On macOS replace `sha256sum` with `shasum -a 256`.

```sh
token=$(openssl rand -hex 32)
kubectl -n borelace create secret generic borelace-join \
  --from-literal=ci="$(printf '%s' "$token" | sha256sum | cut -d' ' -f1)"
helm upgrade borelace charts/borelace -n borelace --reuse-values \
  --set join.tokenSecret=borelace-join
```

Each Secret key is a token name of lowercase letters, digits and hyphens. The operator labels every lease with `borelace.io/join-token` set to that name. Add or remove keys to issue or revoke tokens. The operator reads the mounted Secret on each request, so changes apply once the kubelet refreshes the volume, usually within a minute. Revoking a token stops new leases. Delete existing ones with `kubectl -n borelace delete tunnels.borelace.io -l borelace.io/join-token=ci`.

Enabling the Secret adds `create` on Tunnel objects to the operator's Role and serves the join endpoint on `join.` followed by your domain. `join.maxLeases` caps concurrent leases per token. A client releases its own lease with the attachment credential it generated, so one token holder cannot remove another's lease.

The client reads `BORELACE_RELAY` or `--relay` for the domain and `BORELACE_JOIN_TOKEN` or `--join-token-file` for the token. With a join token it never reads kubeconfig. `--relay-port` still works for local testing through a port-forward.

### Provider webhooks in CI

Give each job its own URL, register it with the provider's test mode, run the test and remove the registration. A provider that cannot send the caller token header needs `allowPublic` on the operator and `--public` on the client. The handler must then verify the provider's signature. This sketch uses Stripe test mode and a handler on port 8080.

```sh
borelace http --public --path /webhooks/stripe --ttl 10m 8080 > url.txt &
until [ -s url.txt ]; do sleep 1; done
endpoint=$(curl -fsS https://api.stripe.com/v1/webhook_endpoints -u "$STRIPE_TEST_KEY:" \
  -d "url=$(head -1 url.txt)" -d 'enabled_events[]=payment_intent.succeeded')
trap 'curl -fsS -X DELETE -u "$STRIPE_TEST_KEY:" \
  "https://api.stripe.com/v1/webhook_endpoints/$(printf "%s" "$endpoint" | jq -r .id)"; kill %1' EXIT
export STRIPE_WEBHOOK_SECRET=$(printf '%s' "$endpoint" | jq -r .secret)
# Start the handler with that secret, create a test payment, then assert on what the handler recorded.
```

## Containers and CI

The image contains the client at `/borelace`. It has no shell and no `/tmp`, and it runs as user 65532. Pass `--token-file` on a writable mount, or use `--public` where the operator allows it. `borelace mcp` writes its token files to the temporary directory, so mount one at `/tmp` to run it in this image.

Inside the cluster the client uses its pod's ServiceAccount. Bind the client Role to a dedicated account and run the client as a sidecar. It reaches the relay through the public hostname, so ingress must be configured.

```sh
kubectl -n borelace create serviceaccount tunnel-client
kubectl -n borelace create rolebinding tunnel-client \
  --role=borelace-client --serviceaccount=borelace:tunnel-client
```

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: preview
  namespace: borelace
spec:
  serviceAccountName: tunnel-client
  containers:
    - name: app
      image: registry.example.com/app:dev
    - name: borelace
      image: ghcr.io/eilst/borelace:VERSION
      command: [/borelace, http, --path, /hooks/review, --ttl, 30m, --token-file, /run/borelace/token, "8080"]
      volumeMounts:
        - name: token
          mountPath: /run/borelace
  volumes:
    - name: token
      emptyDir:
        medium: Memory
```

Outside the cluster, prefer a [join token](#join-tokens) passed as `BORELACE_JOIN_TOKEN`. Otherwise mount a kubeconfig that carries a ServiceAccount token. Kubeconfig files that call a cloud CLI for credentials cannot work in this image. Issue a short-lived token with `kubectl -n borelace create token tunnel-client --duration 1h`. The [README](../README.md#run-in-a-container) shows the Docker invocation. Read the URL from the container's standard output and the caller token from the mounted file.

## Compatibility and upgrades

| Component | Support |
| --- | --- |
| Kubernetes | Chart floor 1.31. Integration tested with K3s 1.35. CI uses kind. |
| CLI | Linux, macOS and Windows on amd64 and arm64. Also in the operator image for Linux containers |
| Operator | Linux on amd64 and arm64 |
| Helm | Standard v2 chart with CRDs in the crds directory |

Helm installs CRDs on first installation. Review the schema diff and apply it separately when upgrading. A schema change affects every instance in the cluster.

```sh
kubectl diff -f charts/borelace/crds/
kubectl apply -f charts/borelace/crds/
helm upgrade borelace charts/borelace -n borelace -f examples/values.yaml --wait
```

A rollout interrupts active connections. Requests in flight may fail. Clients reconnect to their original leases. The TTL starts at Kubernetes creation time and survives restarts.

## Troubleshooting

| Symptom | Check |
| --- | --- |
| Rejected | Read `status.reason`. Check the public access policy, TTL and path. |
| Relay refused the lease | `InvalidJoinToken` means the digest is missing or stale. `LeaseQuota` means the token holds `join.maxLeases` leases. Other reasons match `status.reason`. |
| 401 | Use the caller token for this session. The relay strips that header. |
| 404 | Verify Host, expiry, method and exact unencoded path. |
| 413 or 429 | Check body size, rate and concurrent requests. |
| 502 | Verify your handler is listening on the destination the client was given and returns within the limits. A bare port means IPv4 loopback. |
| 503 | The route is ready but the CLI has disconnected, or the relay is busy. |
| Reconnect loop | Check wildcard DNS, certificate trust, Host preservation and WebSocket upgrades. |

## Removal

Stop clients and remove the remaining Tunnel objects in the dedicated namespace before uninstalling. Helm leaves the shared CRD in place. Never remove it while another installation depends on it.

```sh
kubectl -n borelace get tunnels.borelace.io
helm uninstall borelace -n borelace
```
