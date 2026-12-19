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

Outside the cluster, mount a kubeconfig that carries a ServiceAccount token. Kubeconfig files that call a cloud CLI for credentials cannot work in this image. Issue a short-lived token with `kubectl -n borelace create token tunnel-client --duration 1h`. The [README](../README.md#run-in-a-container) shows the Docker invocation. Read the URL from the container's standard output and the caller token from the mounted file.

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
