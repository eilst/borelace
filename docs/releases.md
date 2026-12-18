# Install a release

Use a tagged [release](https://github.com/eilst/borelace/releases) to install without a Go toolchain. Download the archive for Helm, the CLI for your platform, the signed checksum list and the image reference into an empty directory. The following example uses GitHub CLI, Cosign 3 and a Linux amd64 shell. On macOS use a darwin binary and replace `sha256sum` with `shasum -a 256`.

```sh
version=0.1.0
cli=borelace-linux-amd64
chart=borelace-$version.tgz
gh release download "v$version" -R eilst/borelace \
  -p "$cli" -p "$chart" -p 'SHA256SUMS*' -p image.txt

identity="https://github.com/eilst/borelace/.github/workflows/release.yml@refs/tags/v$version"
issuer=https://token.actions.githubusercontent.com
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" SHA256SUMS || exit 1
for artifact in "$cli" "$chart" image.txt; do
  awk -v file="$artifact" '$2 == file' SHA256SUMS | sha256sum -c - || exit 1
done
```

Stop if any verification fails. Verify the image separately and install it by digest. Use the example domain for local port-forward testing only.

```sh
image=$(cat image.txt)
cosign verify --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" "$image" || exit 1
chmod +x "$cli"
"./$cli" version
helm install borelace "./$chart" -n borelace --create-namespace --wait \
  --set domain=tunnels.example.com --set-string image.digest="${image##*@}"
```

Follow the [HTTPS guide](operations.md#https) to configure ingress for external callers.
