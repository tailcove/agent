package cli

const mainHelp = `tailcove works with your Tailcove logs from a terminal or a CI job.

Usage: tailcove <command> [flags]

  login                     log in with your browser
  logout                    forget the saved login
  whoami                    show the team and user you're logged in as
  sources                   list your sources
  tail [SOURCE] [QUERY]     print new lines as they arrive
  search [SOURCE] [QUERY]   search lines, newest first
  pipe                      pass stdin through and send each line to a source
  dev -- COMMAND            run a command and send its output to a dev source
  init                      set up Tailcove in the project in this directory
  deploy                    record a deploy; --wait gates CI on the deploy check
  sourcemaps upload DIR     upload a build's source maps
  version                   print the version

SOURCE is a source's id (src_...) or its name, and can be left out when your
team has one source. QUERY is written like in the search bar: level:error
status>=500 -host:canary.

Every command takes --api URL (or TAILCOVE_API_URL) for another Tailcove and
--token TOKEN (or TAILCOVE_API_TOKEN) instead of the saved login.
Run 'tailcove help <command>' for its flags. Docs: https://tailcove.dev/docs/cli
`

var commandHelp = map[string]string{
	"login": `Usage: tailcove login [--api URL] [--no-browser]

Shows a code and opens the activation page in your browser. Once you approve
it there, the token is saved in ~/.config/tailcove/config.json, readable by
you only.

  --api URL       log in to another Tailcove (default https://tailcove.dev)
  --no-browser    print the link without opening a browser
`,
	"logout": `Usage: tailcove logout

Forgets the saved token. It keeps working until you revoke it under
Settings, API tokens.
`,
	"whoami": `Usage: tailcove whoami

Shows the team and user of the saved login and checks that the token still
works.
`,
	"sources": `Usage: tailcove sources [--json]

Lists your team's sources: id, name and platform.

  --json    print them as JSON
`,
	"tail": `Usage: tailcove tail [SOURCE] [QUERY...] [flags]

Prints new lines as they arrive, oldest first, until you press Ctrl-C. It
asks for them every 2 seconds, and waits longer when the API says to.

  -n, --lines N    lines from before now to start with (default 10, 0 for none)
  --json           print one JSON object per line
  --utc            show times in UTC instead of local time
  --source S       the source, instead of the first argument

Examples:
  tailcove tail checkout-api
  tailcove tail checkout-api level:error -host:canary
`,
	"search": `Usage: tailcove search [SOURCE] [QUERY...] [flags]

Searches lines, newest first.

  --since D        how far back to look: 15m, 1h, 2d (default 1h)
  --from T         the start of a time range instead: 2026-11-30T09:00,
                   "2026-11-30 09:00:05", an RFC 3339 time or a duration ago
                   (2h); local time unless it names a zone
  --to T           the end of that range (default now)
  --limit N        how many lines to print (default 100)
  --json           print one JSON object per line
  --utc            show times in UTC instead of local time
  --source S       the source, instead of the first argument

Example:
  tailcove search checkout-api 'status>=500' --since 2h --limit 50
`,
	"pipe": `Usage: some-program | tailcove pipe [flags]

Passes stdin through to stdout line by line and sends each line to a source,
in batches. When Tailcove can't be reached the lines are dropped with a
warning on stderr; the pipe itself never stops or fails because of it.

  --token T        the source's ingest token (or TAILCOVE_SOURCE_TOKEN)
  --level L        the level of every line (default: read from the line)
  --host H         the host the lines come from (default: this machine)
  --endpoint URL   the ingest endpoint (or TAILCOVE_ENDPOINT); by default
                   the one that goes with --api

A line that is a JSON object keeps its fields. Secrets are masked before a
line is sent: TAILCOVE_MASK_SECRETS=false turns that off, and
TAILCOVE_SECRET_KEYS (comma separated) adds key names to mask.

Example:
  npm start 2>&1 | TAILCOVE_SOURCE_TOKEN=your-source-token tailcove pipe
`,
	"dev": `Usage: tailcove dev [flags] -- COMMAND [ARGS...]

Runs a command for local development, with its output in your terminal as
usual, and sends every line of it to a dev source of your own: one per
machine and project, made the first time and deleted a while after the last
run. Live tail for it opens in your browser.

If Tailcove can't be reached or you're not logged in, it says so and runs the
command anyway, without sending anything. Ctrl-C and SIGTERM go to the
command (and the programs it started), and tailcove exits with its exit code.
The token needs sources:write.

  --project NAME   the project (default: this directory's name)
  --level L        the level of every line (default: read from the line)
  --no-open        don't open live tail in the browser

Lines are sent like with tailcove pipe: in batches, secrets masked, and with
context.stream set to stdout or stderr.

Examples:
  tailcove dev -- npm run dev
  tailcove dev --project api -- php artisan serve
`,
	"init": `Usage: tailcove init [flags]

Sets up Tailcove in the project in this directory: finds out what it is,
picks or makes a source, installs the client package (after you say yes),
adds TAILCOVE_TOKEN to .env (never replacing one that's there), sends a test
line and says what to do next.

  --yes            don't ask: install, and use or make the source named
                   after this directory
  --source S       use this existing source
  --name N         the name of a new source (default: this directory's name)
  --platform P     skip the detection: laravel, node, python, browser,
                   react-native, flutter or agent
`,
	"deploy": `Usage: tailcove deploy --source S [--version V] [flags]

Records a deploy of the app behind a source. With --wait it then waits for
the deploy check and exits 1 when the check says the deploy made things
worse, so a CI pipeline can stop there.

  --source S        the source (id or name)
  --version V       the version (default: the short commit sha)
  --sha SHA         the commit (default: a pull request's head commit, then
                    GITHUB_SHA, CI_COMMIT_SHA, BITBUCKET_COMMIT, CIRCLE_SHA1,
                    VERCEL_GIT_COMMIT_SHA, then git rev-parse HEAD)
  --env E           the environment, such as production or preview
  --pull-request N  the pull request a preview deploy builds (default: read
                    from GitHub Actions, GitLab, Bitbucket, CircleCI or Vercel)
  --branch B        the branch (default: the pull request's branch)
  --description D   a note, such as the commit title
  --rollback        record a rollback instead of a deploy
  --wait            wait for the deploy check
  --timeout D       how long --wait waits (default 20m)
  --json            print the deploy as JSON

With --wait the exit code is 0 when the check says healthy, no data or
skipped, and 1 when it says regressed or doesn't finish in time. A deploy
with a pull request, or a preview environment, gets the preview check: new
error patterns your production source hasn't logged, and new issues.

Examples:
  tailcove deploy --source checkout-api --version "$GITHUB_REF_NAME" --wait
  tailcove deploy --source checkout-preview --env preview --wait
`,
	"sourcemaps": `Usage: tailcove sourcemaps upload DIR --source S --url-prefix URL [flags]

Uploads every .js.map, .mjs.map and .cjs.map under DIR. A map belongs to the
file at --url-prefix plus its path under DIR, without .map: with
--url-prefix https://app.example.com/assets, the map dist/assets/app.js.map
belongs to https://app.example.com/assets/app.js.

  --source S        the source (id or name)
  --url-prefix URL  where the files in DIR are served from (or a path, /assets)
  --release R       the release the maps belong to
  --dry-run         show what would be uploaded, upload nothing

Example:
  tailcove sourcemaps upload dist/assets --source web \
    --url-prefix https://app.example.com/assets --release "$GITHUB_SHA"
`,
	"version": `Usage: tailcove version

Prints the version of tailcove.
`,
}
