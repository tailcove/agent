<a href="https://tailcove.dev/docs/sending-logs/agent"><picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/agent-dark.svg"><source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/agent-light.svg"><img alt="tailcove-agent: Tailcove for the agent. Version, runtime support, size and license." src="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/agent-dark.svg" width="100%"></picture></a>

<p align="center">
  <a href="https://tailcove.dev/docs/sending-logs/agent">Documentation</a> &nbsp;·&nbsp;
  <a href="https://tailcove.dev/register">Get started free</a> &nbsp;·&nbsp;
  <a href="https://github.com/tailcove/agent/releases">View releases</a> &nbsp;·&nbsp;
  <a href="https://github.com/tailcove/agent/issues/new/choose">Report a bug</a>
</p>

<h3 align="center">Send your server's logs and host metrics to Tailcove with one small program.</h3>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/features-agent-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/features-agent-light.svg">
  <img alt="tailcove-agent features" src="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/features-agent-dark.svg" width="100%">
</picture>

## Install

On a Linux server with systemd, with a source token from your Tailcove source:

```sh
curl -fsSL https://github.com/tailcove/agent/releases/latest/download/install.sh | \
  TAILCOVE_TOKEN=your-source-token TAILCOVE_LOG_PATHS=/var/log/nginx/*.log sh
```

The script downloads the release for your architecture, checks it against the
release's SHA-256 sums, installs `/usr/local/bin/tailcove-agent`, writes
`/etc/tailcove-agent.json` and starts a systemd service.

Or install the package for your distribution from the
[release](https://github.com/tailcove/agent/releases) (amd64 and arm64), then put
your token in `/etc/tailcove-agent.json` and start the service:

```sh
# Debian, Ubuntu
sudo apt install ./tailcove-agent_<version>_amd64.deb
# Fedora, RHEL and compatibles, openSUSE
sudo dnf install ./tailcove-agent-<version>-1.x86_64.rpm     # or: sudo rpm -i --nosignature ...
sudo systemctl enable --now tailcove-agent
```

The package installs `/usr/bin/tailcove-agent` and the unit (and the
[command line tool](#command-line) as `/usr/bin/tailcove`), creates a
`tailcove-agent` user (in the `adm` and `systemd-journal` groups, never `docker`),
and writes `/etc/tailcove-agent.json` once, from the example, readable by root and
the service only. It does not start a service that has no token. Upgrading keeps
your configuration and restarts the service; removing keeps the configuration, and
`apt purge` deletes it with the state. Every release lists the packages' checksums
in `SHA256SUMS`. Or use the container:

```sh
docker run -d --name tailcove-agent --restart always \
  -e TAILCOVE_TOKEN=your-source-token \
  -e TAILCOVE_LOG_PATHS=/var/log/app/*.log \
  -v /var/log/app:/var/log/app:ro \
  ghcr.io/tailcove/agent
```

## Configure

A JSON file (`-config`, or `/etc/tailcove-agent.json`), with environment
variables on top:

```json
{
  "token": "YOUR_SOURCE_TOKEN",
  "logs": [
    { "path": "/var/log/nginx/*.log" },
    { "path": "/var/log/myapp/app.log", "from_beginning": false }
  ],
  "metrics": { "enabled": true, "interval_seconds": 30 },
  "heartbeat": { "enabled": true, "interval_seconds": 30 }
}
```

- `TAILCOVE_TOKEN`, `TAILCOVE_ENDPOINT` (default `https://ingest.tailcove.dev`),
  `TAILCOVE_HOST` (default: the machine's hostname), `TAILCOVE_LOG_PATHS`
  (comma separated), `TAILCOVE_METRICS` (`true` or `false`),
  `TAILCOVE_METRICS_INTERVAL`, `TAILCOVE_HEARTBEAT` (`true` or `false`),
  `TAILCOVE_HEARTBEAT_INTERVAL`, `TAILCOVE_STATE_FILE`, `TAILCOVE_MASK_SECRETS`
  (`true` or `false`), `TAILCOVE_SECRET_KEYS` (comma separated).
- Only `true`, `false`, `1` and `0` are accepted for a switch; anything else is
  an error, not a silent default.
- A plain `http` endpoint is refused unless it is on this machine or you set
  `"insecure": true`, because the token would travel in the clear.

**Secret masking** is on by default. Before a line leaves the machine, the agent
replaces the value after a key that names a secret with `[redacted]`
(`password=hunter2`, `"api_key": "..."`, `Authorization: Bearer ...`,
`?token=...`), and credentials it knows by their shape with `[key]`: JWTs, AWS
access key ids, Stripe secret and webhook keys, GitHub, Slack and Google API
tokens, and whole `-----BEGIN ... PRIVATE KEY-----` blocks. In a line that's a
JSON object, a field whose name is a secret (`password`, `db_password`,
`x-api-key`, `client_secret`, `cookies`, ...) loses its whole value, even a nested
object; `true`, `false` and `null` stay, so `"has_password": true` still reads
right. Names like `max_tokens` or `password_changed_at` aren't touched. Only the
line itself is masked: the host, file name, journald unit and container details
the agent adds are sent as they are. The rules are the same ones Tailcove's own
masking uses, so a line looks the same whichever side masked it.

```json
{
  "token": "YOUR_SOURCE_TOKEN",
  "logs": [{ "path": "/var/log/myapp/app.log" }],
  "mask_secrets": true,
  "secret_keys": ["customer_ssn", "iban"]
}
```

- `secret_keys` adds your own field names. They're compared without case, `-`,
  `_`, `.` or spaces, and match whole names, so `customer_ssn` also covers
  `customerSsn` and `Customer-SSN` but not `customer_ssn_hint`.
  `TAILCOVE_SECRET_KEYS` (comma separated) sets the same list.
- `"mask_secrets": false` or `TAILCOVE_MASK_SECRETS=false` sends lines exactly
  as they're read; the agent says so in its log when it starts.
- A line that can't be masked for any reason is sent as
  `[redacted: masking failed]`, never as it was.

`tailcove-agent check` validates the configuration and asks the API whether the
token is accepted. `tailcove-agent version` prints the version.

## Run as a probe

With a **probe token** the same program checks your monitors from the host's region. Tailcove hands it the
HTTP and TCP checks due for that region, it runs them from here and posts the results; a monitor checked from
several regions is down only when enough of them agree.

```sh
TAILCOVE_TOKEN=tcp_your-probe-token tailcove-agent probe
```

A systemd unit for it is in `packaging/tailcove-probe.service`. A probe token starts with `tcp_` and is created by whoever runs your Tailcove; a source token does not open the
probe endpoints. A probe follows no log files and sends no host metrics. It refuses to connect to private,
loopback, link-local and other non-public addresses, at the moment of connecting, and sends a monitor's headers and
body only to the host the monitor names. It holds no other credential.

## Journald, Docker and Kubernetes

**journald** (Linux with systemd). `"journald": {"enabled": true}` or
`TAILCOVE_JOURNALD=true` follows the journal through `journalctl`, which is
read-only and already on the machine, so there is no library to install. Each
entry becomes a log line with its level (from the syslog priority), time, host
and a `journald` context (unit, identifier, pid). Limit it with `units`
(`["nginx.service", "sshd*"]`) and `min_priority` (`warning` sends warnings and
worse). The journal's cursor is saved, so a restart continues after the last
delivered entry. The service user must be allowed to read the journal: the
packages add it to the `systemd-journal` group.

**Docker.** `"docker": {"enabled": true}` or `TAILCOVE_DOCKER=true` follows the
logs of every running container through `/var/run/docker.sock`
(`TAILCOVE_DOCKER_SOCKET` for another). **Access to that socket is
root-equivalent for whoever can write to it**, which is why it is off by
default; the agent itself only lists containers, inspects one and reads its
logs, never starts, stops or runs anything. Entries carry the container, image
and Compose project and service in a `docker` context; `host` is the container
(or `"host": "host"` for this machine, `"service"` for the Compose service).
`include` and `exclude` take container name globs, `labels` names labels to
keep, and stack traces are joined into one entry (`multiline`). Give the service
user access with `usermod -aG docker tailcove-agent` (which is the root-equivalent
step), or run the agent as a container with the socket mounted read-only.

**Kubernetes.** `"kubernetes": {"enabled": true}` or `TAILCOVE_KUBERNETES=true`
on a node follows every pod's logs and reports container and pod CPU and memory;
the DaemonSet manifest and Helm chart are in Tailcove's repository under
`deploy/agent`, and the settings are in the
[docs](https://tailcove.dev/docs/sending-logs/agent#kubernetes).

## What it sends

**Logs.** Every line appended to a followed file becomes a log line with the
host and the file name. A line that is already a JSON object is sent as it is,
so structured logs keep their fields. Files are followed through rotation and
truncation, globs pick up files created later, and where each file got to is
saved, so a restart neither repeats nor skips lines. A new file that was already
there is followed from its end unless you set `from_beginning`. Lines over 64 KB
are cut and marked. Secrets in a line are masked before it's sent (see
Configure).

**Metrics.** Every interval (30 seconds by default, at least 10), on Linux and macOS:
CPU usage, load, memory, swap, uptime, and per mount and per interface disk and
network figures, named `system.*`. Network and disk figures are counters or
gauges as the kernel reports them; use the `max` or `last` aggregate to chart a
counter. Virtual interfaces (`lo`, `veth*`, `docker*` and so on) are left out by
default, and a mount can be excluded in the configuration. Every distinct mount
and interface is a series that counts toward your plan's series limit.

**Heartbeat.** Every interval (30 seconds by default, at least 10) the agent sends one
point, `system.agent.up` with the value 1 and the host name, and sends the first one
as soon as it starts. It is sent whether or not host metrics are on and whether or not
a log line arrives, so a host or agent that stopped is told apart from one that is
only quiet. Switch it off with `"heartbeat": {"enabled": false}` or
`TAILCOVE_HEARTBEAT=false`. It is one series per host and counts toward your plan's
series limit. To be told when it stops, add a no-data metric alert on
`system.agent.up` (the Sources page has a button for it).

**Delivery.** Batches go out as soon as 500 lines are waiting or a second has
passed. Failures are retried with growing, jittered waits; a `429` or `503`
waits at least as long as the API's `Retry-After`. A batch the API refuses for
what it holds is dropped, with a log line. While the API is unreachable the
agent stops reading further instead of losing lines: the files stay where they
are.

## macOS

The release has `darwin` binaries (Intel and Apple silicon) and a launchd
definition, `packaging/com.tailcove.agent.plist`, with the install commands in its
header. Logs are followed from files; host metrics (CPU, load, memory, swap,
uptime, disk and network) are read by running macOS's own `top`, `sysctl`,
`vm_stat`, `netstat` and `mount`, with the same names as on Linux. journald and
Docker are Linux features of the agent, and Docker Desktop's socket is not
supported.

## Command line

The releases also have `tailcove`, a small command line tool for your terminal
and your CI jobs. It tails and searches your logs, sends any program's output to
a source, sets up a project, records deploys and uploads source maps. It's one
static binary for Linux and macOS (amd64 and arm64), and the `.deb` and `.rpm`
packages above install it as `/usr/bin/tailcove`.

```sh
curl -fsSL https://github.com/tailcove/agent/releases/latest/download/tailcove_linux_amd64.tar.gz | tar -xz tailcove
sudo install tailcove /usr/local/bin/
```

On a Mac, download `tailcove_darwin_arm64.tar.gz` (Apple silicon) or
`tailcove_darwin_amd64.tar.gz` (Intel) instead. Each release lists the archives'
SHA-256 sums in `checksums.txt`.

Log in once. `tailcove login` shows a code and opens the activation page in your
browser; when you approve it there, the token is saved in
`~/.config/tailcove/config.json`, readable by you only. `tailcove whoami` says
which team and user that is, and `tailcove logout` forgets it.

```sh
tailcove login
tailcove sources
```

Follow a source as lines arrive, filtered with the search bar's query language.
A source is named by its name or its id, and you can leave it out when your team
has only one:

```sh
tailcove tail checkout-api level:error -host:canary
```

Search the last two hours, newest first. Add `--json` for one JSON object per
line, ready for `jq`:

```sh
tailcove search checkout-api 'status>=500' --since 2h --limit 50
```

Send a program's output to a source. Each line still shows in your terminal the
moment it's written, and goes to Tailcove in batches with the level read from the
line. If Tailcove can't be reached, the lines are dropped with a warning on
stderr; the pipe itself never stops or fails because of it. This uses the
source's ingest token, not your login:

```sh
npm start 2>&1 | TAILCOVE_SOURCE_TOKEN=your-source-token tailcove pipe
```

Set up a project. Run in its directory, `tailcove init` works out what it is
(Laravel, Node, a browser or React Native app, Python or Flutter, and the agent
for anything else), picks or makes a source, installs the client package once you
say yes, and sends a test line. For an app that runs on a server it adds
`TAILCOVE_TOKEN` to `.env`, without ever replacing one that's there; a browser or
mobile app gets a public key instead, so it says where to make one:

```sh
cd my-app && tailcove init
```

Stop a CI pipeline when a deploy makes things worse. `tailcove deploy` records the
deploy, with the commit from `GITHUB_SHA` (or GitLab's, Bitbucket's, CircleCI's
and Vercel's variables, or git). With `--wait` it then waits for the deploy check
and exits 1 when the check says the deploy regressed, 0 when it's healthy or
there was nothing to compare. In CI, use a token made under Settings, API tokens
with `deploys:write` and `deploys:read`:

```yaml
- name: Record the deploy and wait for its check
  run: tailcove deploy --source checkout-api --version "$GITHUB_REF_NAME" --env production --wait --timeout 20m
  env:
    TAILCOVE_API_TOKEN: ${{ secrets.TAILCOVE_API_TOKEN }}
```

On a pull request, record the preview deploy instead. The pull request number, its head commit and its branch are read
from GitHub Actions, GitLab, Bitbucket, CircleCI or Vercel, or pass `--pull-request` and `--branch`. The check then
looks for error patterns your production source hasn't logged in the past week, and the answer shows on the pull
request as "Tailcove preview check":

```yaml
- name: Check the preview
  run: tailcove deploy --source checkout-preview --env preview --wait
```

Upload a build's source maps, so a stack trace from your minified bundle points
at your own files. Each `.js.map` under the directory belongs to the file at
`--url-prefix` plus its path there, without `.map`. The token needs
`sourcemaps:write`:

```sh
tailcove sourcemaps upload dist/assets --source web --url-prefix https://app.example.com/assets --release "$GITHUB_SHA"
```

Every command takes `--api` (or `TAILCOVE_API_URL`) to talk to another Tailcove,
and `--token` (or `TAILCOVE_API_TOKEN`) instead of the saved login. `tailcove help`
lists the commands and `tailcove help deploy` shows a command's flags. It exits
with 0 when the command worked, 1 when it didn't (or the deploy regressed) and 2
for a command or flag it can't use.

### Local development

Run your dev server through `tailcove dev` and its output goes to Tailcove as
well as your terminal. The first run makes a dev source of your own for this
machine and project (named like `dev · my-laptop · my-app`), later runs reuse
it, and it's deleted a while after the last run, so there's nothing to clean
up. Live tail for it opens in your browser:

```sh
tailcove dev -- npm run dev
tailcove dev --project api -- php artisan serve
```

Everything after `--` is the command. It keeps your keyboard, and its output
shows the moment it's written, unchanged; each line is also sent the way
`tailcove pipe` sends it, with `context.stream` set to `stdout` or `stderr`.
Ctrl-C and SIGTERM go to the command and the programs it started, and `tailcove
dev` exits with the command's exit code. It uses your login (`tailcove login`,
or a token with `sources:write` in `TAILCOVE_API_TOKEN`). When Tailcove can't be
reached or you're not logged in, it prints one warning and runs the command
anyway. `--project` names the project (the directory's name by default),
`--level` sets the level of every line and `--no-open` keeps the browser shut.
The command writes to a pipe rather than the terminal, so a tool that colors its
output only on a terminal needs its own switch for that (`FORCE_COLOR=1` for most
Node tools).

## Build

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

## Help and feedback

- **Docs:** [tailcove.dev/docs/sending-logs/agent](https://tailcove.dev/docs/sending-logs/agent)
- **Bugs and feature requests:** [open an issue](https://github.com/tailcove/agent/issues/new/choose)
- **Security problems:** please email **security@tailcove.dev** instead of opening a public issue.

<br>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/footer-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/footer-light.svg">
  <img alt="Tailcove." src="https://raw.githubusercontent.com/tailcove/.github/main/profile/assets/packages/footer-dark.svg" width="100%">
</picture>

<p align="center">
  <a href="https://tailcove.dev/docs/sending-logs/agent">Documentation</a> &nbsp;·&nbsp;
  <a href="https://tailcove.dev/register">Get started free</a> &nbsp;·&nbsp;
  <a href="https://github.com/tailcove/agent/issues/new/choose">Report a bug</a> &nbsp;·&nbsp;
  <a href="LICENSE">MIT License</a>
</p>

<p align="center">
  <sub>More Tailcove libraries: <a href="https://github.com/tailcove/laravel">Laravel</a> &nbsp;·&nbsp; <a href="https://github.com/tailcove/node">Node.js</a> &nbsp;·&nbsp; <a href="https://github.com/tailcove/python">Python</a> &nbsp;·&nbsp; <a href="https://github.com/tailcove/browser">Browser</a></sub>
</p>
