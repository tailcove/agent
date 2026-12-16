<a href="https://tailcove.dev/docs/sending-logs/agent"><picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/agent-dark.svg"><source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/agent-light.svg"><img alt="tailcove-agent: Tailcove agent. Version, runtime support, size and license." src="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/agent-dark.svg" width="100%"></picture></a>

## Introduction

The Tailcove agent is one small program for your server. It follows your log files and the systemd journal, and Docker or Kubernetes logs when you turn them on, masks secrets before a line leaves the machine, and reports CPU, memory, disk and network to your Tailcove source. Every release also ships `tailcove`, a command line tool for tailing and searching logs, piping a program's output and recording deploys from CI.

## Installation

```sh
curl -fsSL https://github.com/tailcove/agent/releases/latest/download/install.sh | \
  TAILCOVE_TOKEN=your-source-token TAILCOVE_LOG_PATHS=/var/log/nginx/*.log sh
```

Needs Linux with systemd (amd64 or arm64). The `.deb` and `.rpm` packages, the container image and the macOS builds are in the docs.

## Official documentation

Setup, options and examples for Tailcove agent are in the [Tailcove documentation](https://tailcove.dev/docs/sending-logs/agent).

## Contributing

Thank you for considering contributing to Tailcove agent! Please read the [contribution guide](https://github.com/tailcove/.github/blob/main/CONTRIBUTING.md) before you open a pull request.

## Code of conduct

To keep the Tailcove community welcoming to everyone, please review and follow the [Code of Conduct](https://github.com/tailcove/.github/blob/main/CODE_OF_CONDUCT.md).

## Security vulnerabilities

Please review [our security policy](https://github.com/tailcove/.github/blob/main/SECURITY.md) on how to report a security vulnerability. Don't open a public issue for one.

## License

Tailcove agent is open-source software licensed under the [MIT license](https://github.com/tailcove/agent/blob/main/LICENSE).
