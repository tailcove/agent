package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// anyArgs is parse's maxArgs for a command that takes any number of arguments.
const anyArgs = -1

// newFlags is a command's flag set with the flags every command takes.
func newFlags(name string, g *globals) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&g.api, "api", g.api, "")
	fs.StringVar(&g.token, "token", g.token, "")
	fs.BoolVar(&g.help, "help", false, "")
	fs.BoolVar(&g.help, "h", false, "")

	return fs
}

// parse reads a command's flags and arguments. done is true when the command's
// help was asked for and printed; the command then has nothing else to do.
func (a *App) parse(fs *flag.FlagSet, g *globals, args []string, maxArgs int) (positional []string, done bool, err error) {
	positional, err = parseFlags(fs, args)
	if err != nil {
		return nil, false, usageError(fs.Name(), "%v", err)
	}

	if g.help {
		fmt.Fprint(a.Stdout, commandHelp[fs.Name()])

		return nil, true, nil
	}

	if maxArgs >= 0 && len(positional) > maxArgs {
		return nil, false, usageError(fs.Name(), "unexpected argument %q", positional[maxArgs])
	}

	return positional, false, nil
}

// parseFlags parses args against fs and returns the arguments that are not
// flags. Unlike flag.Parse it takes flags after the arguments too (tailcove
// tail api --json), and "--" ends the flags. A word that starts with "-" but
// is no flag of fs is an argument when it could not be a flag at all, such as
// the query term -host:canary; otherwise it is an unknown flag.
func parseFlags(fs *flag.FlagSet, args []string) ([]string, error) {
	var flags, positional []string

	for i := 0; i < len(args); i++ {
		arg := args[i]

		if arg == "--" {
			positional = append(positional, args[i+1:]...)

			break
		}

		if len(arg) < 2 || arg[0] != '-' {
			positional = append(positional, arg)

			continue
		}

		name, _, hasValue := splitFlag(arg)
		known := fs.Lookup(name)

		if known == nil {
			if !looksLikeFlag(name) {
				positional = append(positional, arg)

				continue
			}

			if arg[1] != '-' {
				return nil, fmt.Errorf("unknown flag %s (a query that starts with a minus goes after --, or write NOT instead)", arg)
			}

			return nil, fmt.Errorf("unknown flag %s", arg)
		}

		if isBoolFlag(known) || hasValue {
			flags = append(flags, arg)

			continue
		}

		if i+1 >= len(args) {
			return nil, fmt.Errorf("flag %s needs a value", arg)
		}

		flags = append(flags, "--"+name+"="+args[i+1])
		i++
	}

	if err := fs.Parse(flags); err != nil {
		return nil, err
	}

	return positional, nil
}

// splitFlag splits -name, --name and --name=value.
func splitFlag(arg string) (name, value string, hasValue bool) {
	name = strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")

	if eq := strings.IndexByte(name, '='); eq >= 0 {
		return name[:eq], name[eq+1:], true
	}

	return name, "", false
}

// looksLikeFlag says whether a name could be a flag's: letters, digits, - and
// _, starting with a letter. -5 and -host:canary are search terms, not flags.
func looksLikeFlag(name string) bool {
	if name == "" || !isLetter(name[0]) {
		return false
	}

	for i := 0; i < len(name); i++ {
		c := name[i]
		if !isLetter(c) && !(c >= '0' && c <= '9') && c != '-' && c != '_' {
			return false
		}
	}

	return true
}

func isLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isBoolFlag(f *flag.Flag) bool {
	boolean, ok := f.Value.(interface{ IsBoolFlag() bool })

	return ok && boolean.IsBoolFlag()
}
