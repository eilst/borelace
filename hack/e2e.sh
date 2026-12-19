#!/usr/bin/env bash
# Run only against a disposable cluster prepared by the caller.
set -euo pipefail
: "${BORELACE_TEST_CONTEXT:?set this to the disposable cluster context}"
[[ $(kubectl config current-context) == "$BORELACE_TEST_CONTEXT" ]] || exit 2
ns="borelace-e2e-$RANDOM-$$"
tmp=$(mktemp -d)
client='' echo_pid='' proxy=''
cleanup() {
  for pid in "$client" "$proxy" "$echo_pid"; do
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; fi
  done
  kubectl delete namespace "$ns" --wait=false --ignore-not-found
  rm -rf "$tmp"
}
kubectl create namespace "$ns"
trap cleanup EXIT
join_token=$(openssl rand -hex 32)
kubectl -n "$ns" create secret generic join \
  --from-literal=ci="$(printf '%s' "$join_token" | shasum -a 256 | cut -d' ' -f1)"
helm install test charts/borelace --namespace "$ns" --wait --timeout 120s \
  --set domain=tunnels.example.com,image.repository=borelace,image.tag=dev,join.tokenSecret=join
go build -o "$tmp/echo" ./examples/echo
"$tmp/echo" &
echo_pid=$!
start_proxy() {
  kubectl -n "$ns" port-forward svc/test 18301:80 >"$tmp/pf" 2>&1 &
  proxy=$!
  for _ in {1..60}; do
    if grep -q 'Forwarding from' "$tmp/pf"; then break; fi
    sleep 1
  done
  grep -q 'Forwarding from' "$tmp/pf"
}
start_proxy
if bin/borelace http --namespace "$ns" --ttl 30s --public --relay-port 18301 31233 2>"$tmp/reason"; then exit 1; fi
grep -q PublicDisabled "$tmp/reason"
bin/borelace http --namespace "$ns" --name echo --ttl 2m --path /event --relay-port 18301 --token-file "$tmp/token" 31233 >"$tmp/url" &
client=$!
for _ in {1..50}; do
  if [[ -s $tmp/url ]]; then break; fi
  sleep 1
done
host=$(head -1 "$tmp/url" | cut -d/ -f3)
[[ $host == echo-*.tunnels.example.com ]]
printf 'X-Borelace-Token: %s\n' "$(cat "$tmp/token")" > "$tmp/header"
request() {
  curl -sS --max-time 10 -H "Host: $host" -o "$tmp/reply" -w '%{http_code}' --data-binary 'hello' "$@"
}
base=http://127.0.0.1:18301
[[ $(request "$base/event") == 401 ]]
[[ $(request -H "@$tmp/header" "$base/other") == 404 ]]
[[ $(request -H "@$tmp/header" "$base/event") == 200 ]]
[[ $(cat "$tmp/reply") == hello ]]
kill "$proxy"
wait "$proxy" || true
proxy=''
start_proxy
for _ in {1..30}; do
  if [[ $(wc -l < "$tmp/url") -ge 2 ]]; then break; fi
  sleep 1
done
[[ $(wc -l < "$tmp/url") -ge 2 ]]
[[ $(request -H "@$tmp/header" "$base/event") == 200 ]]
[[ $(cat "$tmp/reply") == hello ]]
kill -INT "$client"
wait "$client"
client=''
[[ ! -f $tmp/token ]]
[[ -z $(kubectl -n "$ns" get tunnels.borelace.io -o name) ]]
# A join token replaces Kubernetes credentials on the client.
join() {
  KUBECONFIG=/dev/null BORELACE_JOIN_TOKEN=$1 bin/borelace http --relay tunnels.example.com --relay-port 18301 \
    --name joined --ttl 2m --path /event --token-file "$tmp/join-token" 31233
}
if join "$(openssl rand -hex 32)" 2>"$tmp/reason"; then exit 1; fi
grep -q InvalidJoinToken "$tmp/reason"
[[ ! -f $tmp/join-token ]]
join "$join_token" >"$tmp/join-url" &
client=$!
for _ in {1..50}; do
  if [[ -s $tmp/join-url ]]; then break; fi
  sleep 1
done
host=$(head -1 "$tmp/join-url" | cut -d/ -f3)
[[ $host == joined-*.tunnels.example.com ]]
printf 'X-Borelace-Token: %s\n' "$(cat "$tmp/join-token")" > "$tmp/header"
[[ $(request -H "@$tmp/header" "$base/event") == 200 ]]
[[ $(cat "$tmp/reply") == hello ]]
[[ -n $(kubectl -n "$ns" get tunnels.borelace.io -l borelace.io/join-token=ci -o name) ]]
kill -INT "$client"
wait "$client"
client=''
[[ ! -f $tmp/join-token ]]
[[ -z $(kubectl -n "$ns" get tunnels.borelace.io -o name) ]]
# No client owns this lease, so only the controller can remove it.
kubectl create -n "$ns" -f - <<'YAML'
apiVersion: borelace.io/v1alpha1
kind: Tunnel
metadata:
  name: orphan
spec:
  ttlSeconds: 30
  public: false
  path: /event
  clientHash: "0000000000000000000000000000000000000000000000000000000000000000"
  accessHash: "1111111111111111111111111111111111111111111111111111111111111111"
YAML
kubectl -n "$ns" wait --for=jsonpath='{.status.phase}'=Ready tunnel/orphan --timeout=15s
kubectl -n "$ns" wait --for=delete tunnel/orphan --timeout=45s
