package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// projectKind is a kind of project init knows, and what it needs.
type projectKind struct {
	platform string // the platform the source is made with
	label    string
	docs     string // the docs page, on the Tailcove site
	// usesToken: the client reads TAILCOVE_TOKEN. Browser and mobile clients
	// take a public key instead, because whatever ships inside an app or a
	// bundle can be read out of it.
	usesToken bool
	next      string
}

var projectKinds = map[string]projectKind{
	"laravel": {
		platform: "laravel", label: "a Laravel app", docs: "/docs/sending-logs/laravel-package", usesToken: true,
		next: "add LOG_STACK=single,tailcove to .env and the tailcove channel to config/logging.php.",
	},
	"node": {
		platform: "node", label: "a Node.js app", docs: "/docs/sending-logs/node", usesToken: true,
		next: "create the client with new Tailcove({ token: process.env.TAILCOVE_TOKEN }) and log with it.",
	},
	"python": {
		platform: "python", label: "a Python app", docs: "/docs/sending-logs/python", usesToken: true,
		next: `add the handler: logger.addHandler(TailcoveHandler(token=os.environ["TAILCOVE_TOKEN"])).`,
	},
	"browser": {
		platform: "browser", label: "a browser app", docs: "/docs/sending-logs/browser",
		next: "call init({ key: 'your-browser-key' }) as your app starts.",
	},
	"react-native": {
		platform: "react-native", label: "a React Native app", docs: "/docs/sending-logs/react-native",
		next: "start the client with your app key, as the docs show.",
	},
	"flutter": {
		platform: "flutter", label: "a Flutter app", docs: "/docs/sending-logs/flutter",
		next: "start the client in main() with your app key, as the docs show.",
	},
	"agent": {
		platform: "docker", label: "a server", docs: "/docs/sending-logs/agent", usesToken: true,
	},
}

// project is what init found in the directory.
type project struct {
	name     string // a key of projectKinds
	kind     projectKind
	evidence string // the file that told, or the flag
	install  []string
}

var (
	// Node frameworks that run a server; a project with one sends from Node.
	serverPackages = []string{"express", "fastify", "koa", "@nestjs/core", "@hapi/hapi", "hono", "@adonisjs/core", "@remix-run/node", "@remix-run/serve"}
	// Frameworks that build a page for the browser.
	browserPackages = []string{"react", "react-dom", "vue", "svelte", "@sveltejs/kit", "@angular/core", "preact", "solid-js", "lit", "next", "nuxt", "vite", "astro"}
	flutterSDK      = regexp.MustCompile(`(?m)^\s*sdk:\s*["']?flutter["']?\s*$`)
)

// detectProject looks at the files in dir: composer.json with Laravel, a
// Flutter pubspec.yaml, package.json (React Native, a Node server or a
// browser app), Python's project files; anything else gets the agent. Laravel
// comes first because a Laravel app has a package.json too, and Python before
// package.json because a Python app often has one for its front end.
func detectProject(dir string) project {
	if composer, ok := readJSONObject(filepath.Join(dir, "composer.json")); ok && hasPackage(composer, "laravel/framework", "require") {
		return newProject("laravel", "composer.json", []string{"composer", "require", "tailcove/laravel"})
	}

	if pubspec, err := os.ReadFile(filepath.Join(dir, "pubspec.yaml")); err == nil && flutterSDK.Match(pubspec) {
		return newProject("flutter", "pubspec.yaml", []string{"flutter", "pub", "add", "tailcove_flutter"})
	}

	pkg, hasPackageJSON := readJSONObject(filepath.Join(dir, "package.json"))

	if hasAny(pkg, []string{"react-native", "expo"}) {
		return newProject("react-native", "package.json", jsInstall(dir, pkg, "@tailcove/react-native"))
	}

	for _, file := range []string{"pyproject.toml", "requirements.txt", "Pipfile", "setup.py"} {
		if fileExists(filepath.Join(dir, file)) {
			return newProject("python", file, pythonInstall(dir))
		}
	}

	if hasPackageJSON {
		// A server framework, or no browser framework at all, is a Node app.
		if hasAny(pkg, serverPackages) || !hasAny(pkg, browserPackages) {
			return newProject("node", "package.json", jsInstall(dir, pkg, "@tailcove/node"))
		}

		return newProject("browser", "package.json", jsInstall(dir, pkg, "@tailcove/browser"))
	}

	return newProject("agent", "", nil)
}

// chosenProject is --platform's project, or the detected one.
func chosenProject(dir, platform string) (project, error) {
	if platform == "" {
		return detectProject(dir), nil
	}

	name := strings.ToLower(strings.TrimSpace(platform))
	if name == "docker" {
		name = "agent"
	}

	pkg, _ := readJSONObject(filepath.Join(dir, "package.json"))

	switch name {
	case "laravel":
		return newProject(name, "--platform", []string{"composer", "require", "tailcove/laravel"}), nil
	case "node":
		return newProject(name, "--platform", jsInstall(dir, pkg, "@tailcove/node")), nil
	case "browser":
		return newProject(name, "--platform", jsInstall(dir, pkg, "@tailcove/browser")), nil
	case "react-native":
		return newProject(name, "--platform", jsInstall(dir, pkg, "@tailcove/react-native")), nil
	case "python":
		return newProject(name, "--platform", pythonInstall(dir)), nil
	case "flutter":
		return newProject(name, "--platform", []string{"flutter", "pub", "add", "tailcove_flutter"}), nil
	case "agent":
		return newProject(name, "--platform", nil), nil
	}

	return project{}, usageError("init", "--platform %q isn't one of laravel, node, python, browser, react-native, flutter or agent", platform)
}

func newProject(name, evidence string, install []string) project {
	return project{name: name, kind: projectKinds[name], evidence: evidence, install: install}
}

// jsInstall is the install command of the package manager the project uses,
// told by its lock file, or else by package.json's packageManager.
func jsInstall(dir string, pkg map[string]any, name string) []string {
	manager := ""

	switch {
	case fileExists(filepath.Join(dir, "pnpm-lock.yaml")):
		manager = "pnpm"
	case fileExists(filepath.Join(dir, "yarn.lock")):
		manager = "yarn"
	case fileExists(filepath.Join(dir, "bun.lockb")), fileExists(filepath.Join(dir, "bun.lock")):
		manager = "bun"
	case fileExists(filepath.Join(dir, "package-lock.json")):
		manager = "npm"
	default:
		declared, _ := pkg["packageManager"].(string)
		manager, _, _ = strings.Cut(declared, "@")

		if manager != "pnpm" && manager != "yarn" && manager != "bun" {
			manager = "npm"
		}
	}

	if manager == "npm" {
		return []string{"npm", "install", name}
	}

	return []string{manager, "add", name}
}

func pythonInstall(dir string) []string {
	switch {
	case fileExists(filepath.Join(dir, "uv.lock")):
		return []string{"uv", "add", "tailcove"}
	case fileExists(filepath.Join(dir, "poetry.lock")):
		return []string{"poetry", "add", "tailcove"}
	case fileExists(filepath.Join(dir, "Pipfile")):
		return []string{"pipenv", "install", "tailcove"}
	}

	return []string{"pip", "install", "tailcove"}
}

func (a *App) initProject(ctx context.Context, g globals, args []string) error {
	fs := newFlags("init", &g)
	yes := fs.Bool("yes", false, "")
	fs.BoolVar(yes, "y", false, "")
	named := fs.String("source", "", "")
	nameFlag := fs.String("name", "", "")
	platform := fs.String("platform", "", "")

	if _, done, err := a.parse(fs, &g, args, 0); done || err != nil {
		return err
	}

	if !*yes && !a.StdinTTY {
		return usageError("init", "init asks a question or two: run it in a terminal, or pass --yes to take the defaults")
	}

	proj, err := chosenProject(a.Dir, *platform)
	if err != nil {
		return err
	}

	s, err := a.session(g)
	if err != nil {
		return err
	}

	c, err := s.client(a)
	if err != nil {
		return err
	}

	out := a.Stdout

	switch {
	case proj.name == "agent" && proj.evidence == "":
		fmt.Fprintln(out, "There's no app here that Tailcove has a client for, so the agent is the way in: it follows log files and the journal on a server.")
	case proj.evidence == "--platform":
		fmt.Fprintf(out, "Setting up %s.\n", proj.kind.label)
	default:
		fmt.Fprintf(out, "This looks like %s (%s).\n", proj.kind.label, proj.evidence)
	}

	name := strings.TrimSpace(*nameFlag)
	if name == "" {
		name = filepath.Base(a.Dir)
	}

	source, token, err := a.chooseSource(ctx, c, proj, *named, name, *yes)
	if err != nil {
		return err
	}

	problems := 0

	if len(proj.install) > 0 && !a.installClient(ctx, proj, *yes) {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		problems++
	}

	web := webBase(s.api)
	settings := web + "/sources/" + url.PathEscape(source.ID) + "/settings"
	testToken := token

	if proj.kind.usesToken {
		envToken, err := a.storeToken(ctx, filepath.Join(a.Dir, ".env"), token, source, settings)
		if err != nil {
			a.notice("tailcove: couldn't update .env: %v", err)

			problems++
		}

		testToken = firstNonEmpty(token, envToken)
	} else {
		switch proj.name {
		case "browser":
			fmt.Fprintf(out, "The browser client takes a public browser key, not the ingest token (anything in a bundle can be read): make one on %s and pass it as key.\n", settings)
		default:
			fmt.Fprintf(out, "Apps never carry the ingest token, they use an app key: make one under Mobile apps on %s and add your app's id there.\n", settings)
		}
	}

	if testToken != "" {
		if err := a.sendTestLine(ctx, ingestEndpoint(s.api), testToken); err != nil {
			a.notice("tailcove: the test line didn't go through: %v", err)

			problems++
		} else {
			fmt.Fprintln(out, "Sent a test line.")
		}
	}

	fmt.Fprintln(out)

	if proj.name == "agent" {
		note := ""
		if token != "" {
			note = fmt.Sprintf(" (%s; the whole token is in .env)", maskToken(token))
		}

		fmt.Fprintf(out, "Next, install the agent on the server with this source's token%s:\n  curl -fsSL https://github.com/tailcove/agent/releases/latest/download/install.sh | sudo TAILCOVE_TOKEN=your-source-token sh\n", note)
	} else {
		fmt.Fprintf(out, "Next, %s\n", proj.kind.next)
	}

	fmt.Fprintf(out, "Docs: %s%s\n", web, proj.kind.docs)
	fmt.Fprintf(out, "Watch lines arrive at %s/sources/%s/tail, or run: tailcove tail %s\n", web, url.PathEscape(source.ID), shellWord(source.label()))

	if problems > 0 {
		return quietFailure()
	}

	return nil
}

// createdSource is the answer to POST /sources: the source, and its ingest
// token, which is in this answer and nowhere else.
type createdSource struct {
	sourceInfo
	IngestToken string `json:"ingestToken"`
}

// chooseSource is the source the project sends to and, when init made it, its
// ingest token. --source names an existing one; --yes takes the source named
// after the project or makes it; otherwise the person picks.
func (a *App) chooseSource(ctx context.Context, c *client, proj project, named, name string, yes bool) (sourceInfo, string, error) {
	if named != "" {
		source, _, err := a.resolveSource(ctx, c, "init", named, nil)
		if err != nil {
			return sourceInfo{}, "", err
		}

		fmt.Fprintf(a.Stdout, "Using the source %s.\n", source.label())

		return source, "", nil
	}

	listed, err := listSources(ctx, c)
	if err != nil {
		return sourceInfo{}, "", err
	}

	sameName, _ := matchSource(listed, name)

	if yes || len(listed) == 0 {
		if sameName != nil {
			fmt.Fprintf(a.Stdout, "Using the source %s, which has this project's name.\n", sameName.label())

			return *sameName, "", nil
		}

		return a.createSource(ctx, c, name, proj.kind.platform)
	}

	// A read-only login can only pick a source that's there.
	canCreate := c.mayWrite("sources:write") == nil
	choices := len(listed)

	if canCreate {
		choices++
	}

	fmt.Fprintln(a.Stdout, "Which source should this project send to?")

	fallback := choices

	for i, source := range listed {
		note := ""
		if source.Platform != "" {
			note = " (" + source.Platform + ")"
		}

		fmt.Fprintf(a.Stdout, "  %d) %s%s\n", i+1, oneLine(source.label()), note)

		if sameName != nil && source.ID == sameName.ID {
			fallback = i + 1
		}
	}

	if canCreate {
		fmt.Fprintf(a.Stdout, "  %d) a new %s source named %q\n", len(listed)+1, proj.kind.platform, name)
	}

	for tries := 0; tries < 3; tries++ {
		answer, ok := a.ask(fmt.Sprintf("Choose [%d]: ", fallback))
		if !ok {
			return sourceInfo{}, "", usageError("init", "no source was picked")
		}

		choice := fallback

		if answer != "" {
			if choice, err = strconv.Atoi(answer); err != nil {
				choice = 0
			}
		}

		switch {
		case choice >= 1 && choice <= len(listed):
			fmt.Fprintf(a.Stdout, "Using the source %s.\n", listed[choice-1].label())

			return listed[choice-1], "", nil
		case choice == len(listed)+1 && canCreate:
			return a.createSource(ctx, c, name, proj.kind.platform)
		}

		fmt.Fprintf(a.Stdout, "Pick a number from 1 to %d.\n", choices)
	}

	return sourceInfo{}, "", usageError("init", "no source was picked")
}

func (a *App) createSource(ctx context.Context, c *client, name, platform string) (sourceInfo, string, error) {
	if err := c.mayWrite("sources:write"); err != nil {
		return sourceInfo{}, "", err
	}

	var created data[createdSource]

	if err := c.call(ctx, http.MethodPost, "/sources", nil, map[string]string{"name": name, "platform": platform}, &created); err != nil {
		return sourceInfo{}, "", c.explain(err, "sources:write")
	}

	source := created.Data.sourceInfo
	if source.ID == "" {
		return sourceInfo{}, "", failure("the source was made, but the answer doesn't say which it is")
	}

	fmt.Fprintf(a.Stdout, "Made the source %s (%s).\n", source.label(), source.ID)

	return source, created.Data.IngestToken, nil
}

// installClient shows the install command and runs it after a yes (or with
// --yes). It returns false when the install didn't happen and should have.
func (a *App) installClient(ctx context.Context, proj project, yes bool) bool {
	command := strings.Join(proj.install, " ")

	fmt.Fprintf(a.Stdout, "The client installs with: %s\n", command)

	if !yes && !a.confirm("Run it now?") {
		fmt.Fprintln(a.Stdout, "Run it yourself when you're ready.")

		return true
	}

	if err := a.Exec(ctx, a.Dir, proj.install[0], proj.install[1:]...); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			a.notice("tailcove: %s isn't installed here; install the client with %s once it is", proj.install[0], command)
		} else if ctx.Err() == nil {
			a.notice("tailcove: %s didn't finish (%v); run it yourself", command, err)
		}

		return false
	}

	return true
}

// storeToken puts a new source's token in .env as TAILCOVE_TOKEN, never
// replacing a value that is there (an empty TAILCOVE_TOKEN= is filled in). It
// returns the token .env already held, if any.
func (a *App) storeToken(ctx context.Context, envPath, token string, source sourceInfo, settings string) (string, error) {
	current, present, err := readEnvToken(envPath)
	if err != nil {
		return "", err
	}

	switch {
	case token == "" && current != "":
		fmt.Fprintln(a.Stdout, "TAILCOVE_TOKEN is already in .env, so that's the token used.")

		return current, nil
	case token == "":
		fmt.Fprintf(a.Stdout, "An existing source's token is shown only once, when it's made. Rotate it on %s (whatever sends with the old one then stops) and put it in .env as TAILCOVE_TOKEN.\n", settings)

		return "", nil
	case current != "":
		note := fmt.Sprintf("# tailcove init made the source %s (%s). To send there, use this token instead of the TAILCOVE_TOKEN above:\n# TAILCOVE_TOKEN=%s\n", oneLine(source.label()), source.ID, token)

		if err := appendEnv(envPath, note); err != nil {
			return current, err
		}

		fmt.Fprintf(a.Stdout, ".env already has a TAILCOVE_TOKEN, so it was left as it is. The new source's token (%s) is in .env as a comment below it.\n", maskToken(token))
	case present:
		if err := fillEnvToken(envPath, token); err != nil {
			return "", err
		}

		fmt.Fprintf(a.Stdout, "Filled in TAILCOVE_TOKEN=%s in .env.\n", maskToken(token))
	default:
		if err := appendEnv(envPath, "TAILCOVE_TOKEN="+token+"\n"); err != nil {
			return "", err
		}

		fmt.Fprintf(a.Stdout, "Added TAILCOVE_TOKEN=%s to .env.\n", maskToken(token))
	}

	a.warnIfEnvTracked(ctx)

	return current, nil
}

// warnIfEnvTracked says so when .env, which now holds a token, isn't ignored
// by git and could be committed.
func (a *App) warnIfEnvTracked(ctx context.Context) {
	if a.Git == nil {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if inside, err := a.Git(ctx, a.Dir, "rev-parse", "--is-inside-work-tree"); err != nil || inside != "true" {
		return
	}

	if _, err := a.Git(ctx, a.Dir, "check-ignore", "-q", ".env"); err != nil {
		a.notice("tailcove: git doesn't ignore .env; add it to .gitignore so the token is never committed")
	}
}

// envTokenLine is a TAILCOVE_TOKEN assignment in a .env file.
var envTokenLine = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?TAILCOVE_TOKEN[ \t]*=(.*)$`)

// readEnvToken returns the value of TAILCOVE_TOKEN in a .env file, and
// whether the file assigns it at all (TAILCOVE_TOKEN= is there, but empty).
func readEnvToken(path string) (string, bool, error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}

	if err != nil {
		return "", false, err
	}

	match := envTokenLine.FindSubmatch(content)
	if match == nil {
		return "", false, nil
	}

	return envValue(string(match[1])), true, nil
}

// envValue reads a .env value: quotes removed, a comment after it dropped.
func envValue(raw string) string {
	value := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))

	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') {
		if end := strings.IndexByte(value[1:], value[0]); end >= 0 {
			return value[1 : end+1]
		}
	}

	if hash := strings.Index(value, " #"); hash >= 0 {
		value = value[:hash]
	}

	if strings.HasPrefix(value, "#") {
		return ""
	}

	return strings.TrimSpace(value)
}

// appendEnv adds text at the end of a .env file, on a line of its own,
// making the file (readable by its owner only) when there is none.
func appendEnv(path, text string) error {
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}

	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		text = "\n" + text
	}

	if _, err := file.WriteString(text); err != nil {
		file.Close()

		return err
	}

	return file.Close()
}

// fillEnvToken writes the token into an empty TAILCOVE_TOKEN= line, leaving
// the rest of the file as it was.
func fillEnvToken(path, token string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	location := envTokenLine.FindSubmatchIndex(content)
	if location == nil {
		return appendEnv(path, "TAILCOVE_TOKEN="+token+"\n")
	}

	line := content[location[0]:location[1]]
	ending := ""

	if bytes.HasSuffix(line, []byte("\r")) {
		ending = "\r"
	}

	prefix := string(content[location[0]:location[2]])
	updated := append(append([]byte{}, content[:location[0]]...), []byte(prefix+token+ending)...)
	updated = append(updated, content[location[1]:]...)

	return os.WriteFile(path, updated, info.Mode().Perm())
}

func (a *App) sendTestLine(ctx context.Context, endpoint, token string) error {
	body := mustJSON(map[string]any{
		"message": "Hello from tailcove init: this source is ready for your logs",
		"level":   "info",
		"host":    a.hostname(),
		"context": map[string]string{"sent_by": "tailcove init"},
	})

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}

	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", a.userAgent())

	response, err := a.HTTP.Do(request)
	if err != nil {
		return fmt.Errorf("can't reach %s (%v)", request.URL.Host, plainNetworkError(err))
	}

	defer response.Body.Close()

	switch {
	case response.StatusCode >= 200 && response.StatusCode < 300:
		return nil
	case response.StatusCode == http.StatusUnauthorized:
		return errors.New("the ingest endpoint refused the token (HTTP 401)")
	}

	return fmt.Errorf("the ingest endpoint answered HTTP %d", response.StatusCode)
}

// ask shows a prompt and reads one line of the answer; false when the input
// has ended.
func (a *App) ask(prompt string) (string, bool) {
	fmt.Fprint(a.Stdout, prompt)

	if a.input == nil {
		a.input = bufio.NewReader(a.Stdin)
	}

	line, err := a.input.ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(a.Stdout)

		return "", false
	}

	return strings.TrimSpace(line), true
}

// confirm asks a yes or no question whose answer is yes unless it's no. An
// input that has ended is a no.
func (a *App) confirm(question string) bool {
	for tries := 0; tries < 3; tries++ {
		answer, ok := a.ask(question + " [Y/n] ")
		if !ok {
			return false
		}

		switch strings.ToLower(answer) {
		case "", "y", "yes":
			return true
		case "n", "no":
			return false
		}
	}

	return false
}

// maskToken shows enough of a token to recognize it and not enough to use it.
func maskToken(token string) string {
	if len(token) < 12 {
		return "…"
	}

	return token[:4] + "…" + token[len(token)-4:]
}

// shellWord quotes a source name for a command line when it needs it.
func shellWord(word string) string {
	if word != "" && strings.Trim(word, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") == "" {
		return word
	}

	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// readJSONObject reads a JSON file that holds an object.
func readJSONObject(path string) (map[string]any, bool) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}

	var object map[string]any
	if json.Unmarshal(content, &object) != nil || object == nil {
		return nil, false
	}

	return object, true
}

// hasPackage says whether a manifest's dependency sections name a package.
func hasPackage(manifest map[string]any, name string, sections ...string) bool {
	for _, section := range sections {
		if packages, ok := manifest[section].(map[string]any); ok {
			if _, ok := packages[name]; ok {
				return true
			}
		}
	}

	return false
}

func hasAny(pkg map[string]any, names []string) bool {
	for _, name := range names {
		if hasPackage(pkg, name, "dependencies", "devDependencies") {
			return true
		}
	}

	return false
}

func fileExists(path string) bool {
	info, err := os.Stat(path)

	return err == nil && !info.IsDir()
}
