package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"text/tabwriter"
)

// sourceInfo is a source as GET /sources lists it.
type sourceInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
}

// label is how a source is named in messages: its name, or its id when that
// is all the command was given.
func (s sourceInfo) label() string {
	return firstNonEmpty(s.Name, s.ID)
}

func (a *App) sources(ctx context.Context, g globals, args []string) error {
	fs := newFlags("sources", &g)
	asJSON := fs.Bool("json", false, "")

	if _, done, err := a.parse(fs, &g, args, 0); done || err != nil {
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

	var listed data[[]json.RawMessage]
	if err := c.call(ctx, http.MethodGet, "/sources", nil, nil, &listed); err != nil {
		return err
	}

	if *asJSON {
		for _, raw := range listed.Data {
			if err := writeCompactJSON(a.Stdout, raw); err != nil {
				return err
			}
		}

		return nil
	}

	if len(listed.Data) == 0 {
		a.notice("Your team has no sources yet: tailcove init makes one for the project you're in.")

		return nil
	}

	table := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "ID\tNAME\tPLATFORM")

	for _, raw := range listed.Data {
		var source sourceInfo

		if json.Unmarshal(raw, &source) == nil {
			fmt.Fprintf(table, "%s\t%s\t%s\n", source.ID, oneLine(source.Name), orDefault(source.Platform, "-"))
		}
	}

	return table.Flush()
}

// listSources is GET /sources.
func listSources(ctx context.Context, c *client) ([]sourceInfo, error) {
	var listed data[[]sourceInfo]
	if err := c.call(ctx, http.MethodGet, "/sources", nil, nil, &listed); err != nil {
		return nil, err
	}

	return listed.Data, nil
}

// isSourceID says whether a word is a source's public id rather than a name.
func isSourceID(word string) bool {
	return strings.HasPrefix(word, "src_") && len(word) > len("src_")
}

// resolveSource finds the source a command is about, and returns the
// arguments it did not use. The source is named by --source (named), or else
// by the first argument when that is an id or a source's name; an id is used
// as it is, with no request. When neither names one and the team has exactly
// one source, that source is meant and every argument is left over.
func (a *App) resolveSource(ctx context.Context, c *client, command, named string, args []string) (sourceInfo, []string, error) {
	if named != "" {
		if isSourceID(named) {
			return sourceInfo{ID: named}, args, nil
		}

		listed, err := a.listSourcesFor(ctx, c, named)
		if err != nil {
			return sourceInfo{}, nil, err
		}

		found, err := matchSource(listed, named)
		if err != nil {
			return sourceInfo{}, nil, err
		}

		if found == nil {
			return sourceInfo{}, nil, failure("no source is named %q; yours: %s", named, sourceNames(listed))
		}

		return *found, args, nil
	}

	if len(args) > 0 && isSourceID(args[0]) {
		return sourceInfo{ID: args[0]}, args[1:], nil
	}

	listed, err := a.listSourcesFor(ctx, c, "")
	if err != nil {
		return sourceInfo{}, nil, err
	}

	if len(args) > 0 {
		found, err := matchSource(listed, args[0])
		if err != nil {
			return sourceInfo{}, nil, err
		}

		if found != nil {
			return *found, args[1:], nil
		}
	}

	switch {
	case len(listed) == 1:
		return listed[0], args, nil
	case len(listed) == 0:
		return sourceInfo{}, nil, failure("your team has no sources yet: tailcove init makes one")
	case len(args) > 0:
		return sourceInfo{}, nil, failure("no source is named %q (name the source first, or use --source); yours: %s", args[0], sourceNames(listed))
	}

	return sourceInfo{}, nil, usageError(command, "which source? Name it (or use --source); yours: %s", sourceNames(listed))
}

// listSourcesFor lists the sources to find one by name, and says what to do
// when the token may not list them (a CI token with only deploy abilities).
func (a *App) listSourcesFor(ctx context.Context, c *client, name string) ([]sourceInfo, error) {
	listed, err := listSources(ctx, c)
	if err == nil {
		return listed, nil
	}

	var refused *apiError
	if errors.As(err, &refused) && refused.status == http.StatusForbidden {
		if name != "" {
			refused.hint = fmt.Sprintf("this token may not list sources to find %q by name; use the source's id (src_...) instead", name)
		} else {
			refused.hint = "this token may not list sources; name the source by its id (src_...)"
		}
	}

	return nil, err
}

// matchSource finds a source by its exact name, or else by its name in any
// case; two sources with that name are an error, since either could be meant.
func matchSource(listed []sourceInfo, name string) (*sourceInfo, error) {
	for _, exact := range []bool{true, false} {
		var found []sourceInfo

		for _, source := range listed {
			if source.Name == name || (!exact && strings.EqualFold(source.Name, name)) {
				found = append(found, source)
			}
		}

		if len(found) == 1 {
			return &found[0], nil
		}

		if len(found) > 1 {
			ids := make([]string, len(found))
			for i, source := range found {
				ids[i] = source.ID
			}

			return nil, failure("%d sources are named %q; use the id of the one you mean: %s", len(found), name, strings.Join(ids, ", "))
		}
	}

	return nil, nil
}

func sourceNames(listed []sourceInfo) string {
	names := make([]string, 0, len(listed))

	for i, source := range listed {
		if i == 10 {
			names = append(names, fmt.Sprintf("and %d more", len(listed)-10))

			break
		}

		names = append(names, source.label())
	}

	return strings.Join(names, ", ")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}

	return fmt.Sprintf("%d %ss", n, word)
}

// oneLine keeps a value that someone typed on one line of a table.
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
