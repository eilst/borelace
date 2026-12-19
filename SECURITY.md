# Security policy

Report suspected vulnerabilities through [a private security advisory](https://github.com/eilst/borelace/security/advisories/new). Include the affected revision, configuration and a minimal reproduction with synthetic data. Omit credentials, kubeconfig files and real payloads. During alpha, fixes target the main branch and the latest release.

## Trust model

Use a dedicated cluster namespace for each group of mutually trusted developers. Anyone with the client Role can delete another member's lease. Installers control the CRD and status writers control the destination hostname. Trust the kubeconfig, operator, ingress, DNS and TLS operators with all traffic. TLS terminates at ingress. The relay and the local handler see plaintext. A local port-forward also requires trusting the process listening on that port.

The CLI generates independent random 256-bit credentials for caller access and relay attachment. The Tunnel stores SHA-256 digests. The attachment token stays in process memory. The caller token file uses exclusive creation and owner-only permissions on Unix. On Windows, choose a directory with a private ACL. Delete leftover files after a crash. Treat the URL as discoverable.

A join token is a bearer credential for creating leases. Anyone holding it can open tunnels up to the per-token quota, within the operator's lifetime and public access policy. It grants nothing else in the cluster and cannot release another holder's lease. Store it as a CI secret, issue one for each system, and remove its digest to revoke it. The cluster stores digests only. The join endpoint is reachable by anyone who can reach the relay, so keep tokens at the generated 256 bits.

## Before exposing a handler

- Bind a dedicated handler on IPv4 loopback when the client runs beside it. When you forward to `HOST:PORT`, the client becomes a path from the internet into that network. Name a single-purpose handler, never a metadata service, database or control plane address. Avoid admin listeners and endpoints with method overrides. Treat query strings and headers as untrusted, including vendor-specific identity headers.
- Require provider signatures and check freshness and replay in the handler. Public mode bypasses caller token checks. The relay passes Authorization through to the handler.
- Use a separate registrable domain. Enforce HTTPS, request limits and rate limits at ingress. Disable caching, path rewrites and logging of headers, bodies and query strings. Limit access to the relay Service.
- Keep private values outside this repository. Choose a short lease. Stop the client to disconnect immediately. If the Kubernetes API is unavailable, the relay can continue to honor cached routes until expiry.

## Agent access

`borelace mcp` lets a coding agent create tunnels with your Kubernetes credentials. Treat the agent as untrusted input to that command.

- List only the destinations the agent needs. It cannot name any other host or port, and it cannot raise `--max-ttl`.
- Leave `--allow-public` off unless a provider cannot send the token header. The operator's `allowPublic` setting still applies.
- The agent learns the path of the caller token file. An agent that can read files can read the token. That token only admits callers to the agent's own tunnel.
- Request and response bodies never pass through the server's tool results. Whatever your handler logs or returns to the agent is your handler's responsibility.
- The server holds at most 8 tunnels and removes them when its input closes. Leases left by a crash expire on their own.

Borelace is alpha software. It has no independent security audit. It is intended for temporary development endpoints within one trust boundary.
