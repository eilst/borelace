# Contributing

Start with a small reproducer or a failing test. Keep changes focused, use synthetic examples and describe any compatibility or permission changes. Follow the [security policy](SECURITY.md) for private reports.

Install Go 1.26 or newer, Make, Helm and ShellCheck. Run these checks from the checkout.

```sh
make check test
shellcheck hack/*.sh
```

For the cluster test, use a disposable kind cluster with Docker and kubectl. The test installs a cluster-wide CRD and removes its temporary namespace on exit. Use free local ports 18301 and 31233.

```sh
kind create cluster --name borelace
make image
kind load docker-image borelace:dev --name borelace
BORELACE_TEST_CONTEXT=kind-borelace make e2e
kind delete cluster --name borelace
```

Keep the Go API types and CRD schema in sync. Include regression tests for routing and permission boundaries. Contributions are licensed under Apache 2.0.
