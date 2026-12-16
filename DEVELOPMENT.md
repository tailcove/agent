# Development

## Build and test

```sh
go build ./cmd/tailcove-agent
go build ./cmd/tailcove       # the command line tool
go test -race ./...
sh tests/install_test.sh      # install.sh against a release built on the spot
sh tests/package_test.sh      # the .deb and .rpm: contents and maintainer scripts
sh packaging/build-packages.sh 0.2.0 dist/packages    # needs dpkg-deb; the .rpm is written by packaging/mkrpm
```

Go 1.24 or newer; the standard library is the only dependency.

## Releases

Pushing a `v*` tag runs the publish workflow. It first builds the packages and
installs them for real (the `.deb` on a runner, the `.rpm` in Fedora, AlmaLinux
and openSUSE containers); only then does it build the Linux and macOS binaries
of the agent and of `tailcove`, attach them and the packages to a GitHub release
with `checksums.txt`, `SHA256SUMS` and `install.sh`, and push
`ghcr.io/tailcove/agent`. No registry token is stored anywhere. The `ci` workflow runs the tests on Linux and macOS,
builds for every target, and runs the same package installs on every change.

