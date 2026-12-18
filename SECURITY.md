# Security policy

Report suspected vulnerabilities through [a private security advisory](https://github.com/eilst/borelace/security/advisories/new). Include the affected revision, configuration and a minimal reproduction with synthetic data. Omit credentials, kubeconfig files and real payloads. During alpha, fixes target the main branch and the latest release.

## Trust model

Use a dedicated cluster namespace for each group of mutually trusted developers. Anyone with the client Role can delete another member's lease. Installers control the CRD and status writers control the destination hostname. Trust the kubeconfig, operator, ingress, DNS and TLS operators with all traffic. TLS terminates at ingress. The relay and the local handler see plaintext. A local port-forward also requires trusting the process listening on that port.

The CLI generates independent random 256-bit credentials for caller access and relay attachment. The Tunnel stores SHA-256 digests. The attachment token stays in process memory. The caller token file uses exclusive creation and owner-only permissions on Unix. On Windows, choose a directory with a private ACL. Delete leftover files after a crash. Treat the URL as discoverable.

## Before exposing a handler

- Bind a dedicated handler on IPv4 loopback. Avoid admin listeners and endpoints with method overrides. Treat query strings and headers as untrusted, including vendor-specific identity headers.
- Require provider signatures and check freshness and replay in the handler. Public mode bypasses caller token checks. The relay passes Authorization through to the handler.
- Use a separate registrable domain. Enforce HTTPS, request limits and rate limits at ingress. Disable caching, path rewrites and logging of headers, bodies and query strings. Limit access to the relay Service.
- Keep private values outside this repository. Choose a short lease. Stop the client to disconnect immediately. If the Kubernetes API is unavailable, the relay can continue to honor cached routes until expiry.

Borelace is alpha software. It has no independent security audit. It is intended for temporary development endpoints within one trust boundary.
