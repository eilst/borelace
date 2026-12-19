# Architecture

## Lease lifecycle

1. The CLI creates a namespaced Tunnel using kubeconfig. Its immutable spec records the exact path, lifetime, access policy and credential digests.
2. The controller validates the spec against operator policy. It derives a hostname from the name, a digest of the Kubernetes UID and the configured suffix. Reusing a name produces a different URL.
3. The controller registers a route and publishes Ready with the URL and expiry. Ready means the relay knows the route. A caller gets 503 until a client connects. Rejected leases carry a reason.
4. The CLI opens an outbound WebSocket to the route's reserved connection path. The relay authenticates the attachment credential and allows one live session. The CLI checks the lease UID and phase before reconnecting.
5. On exit the CLI requests deletion with a UID precondition. The controller removes revoked routes and schedules expiry relative to creation time. The relay independently checks the deadline on requests and closes expired sessions.

The Kubernetes API stores leases. A single operator process holds live connections in memory. Restarting it rebuilds the route table from Kubernetes. The CLI reconnects and callers handle any failed deliveries. The relay keeps no delivery queue or request history.

## Request flow

The relay matches the Host, method and escaped path, enforces access and capacity limits, and buffers the request. It sends one HTTP exchange per yamux stream over the WebSocket. This allows concurrent calls without replaying a failed POST. The local client validates the method and path again, rewrites Host and the destination to the selected `HOST:PORT`, and forwards the query and body.

Both ends strip proxy headers, cookies and the tunnel access header. The relay buffers and limits the response before sending it to the caller. Applications that sign absolute URLs should configure the external URL explicitly in their verification logic.

## Join tokens

With `join.tokenSecret` set, the operator serves a join endpoint on a reserved hostname that no lease can be assigned. A client presents a bearer token. The operator compares its SHA-256 digest with the mounted Secret, checks the request against the same policy as the controller, counts the token's labelled leases and creates the Tunnel itself. It registers the route before replying, so the returned URL accepts a client connection at once. The controller then treats the lease like any other.

The client keeps both credentials it generated. It attaches with one, and sends a DELETE with the same credential to the lease's connection path to release it. A client that joined this way cannot read lease status, so it stops reconnecting after the relay refuses its credential three times in a row.

## Agent server

`borelace mcp` runs the same lease lifecycle for each `open_tunnel` call and keeps the client sessions inside one process. Its command line fixes the allowed destinations, the maximum lifetime and whether public access may be requested. Tool arguments are checked against that list before any Kubernetes call. A tool call returns once the relay has accepted the client connection, so the URL it reports is ready for callers.

## Extension points

Use Helm values for installation policy and routing. Manage certificates, DNS, user bindings and ingress-specific annotations outside the controller. Keep provider authentication and request processing in the application. See the [operations guide](operations.md) for deployment and removal.
