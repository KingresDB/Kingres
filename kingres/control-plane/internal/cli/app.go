// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// Version is the version of the CLI; the build sets it with -ldflags.
var Version = "dev"

// App is one run of the CLI with its environment, so that tests run it in
// process against a fake server.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Getenv func(string) string
	// Transport replaces the HTTP transport (tests of the client use a fake server instead).
	Transport http.RoundTripper
	// Sleep replaces the waits between polls and retries.
	Sleep func(ctx context.Context, d time.Duration) error
	// PollInterval is the first wait between two looks at a task (default 1s, growing to 5s).
	PollInterval time.Duration
	// IsTerminal says whether the input is a terminal (the prompts need one).
	IsTerminal func() bool
	// ReadPassword reads a line without echo from the terminal.
	ReadPassword func(ctx context.Context, prompt string, stderr io.Writer) (string, error)
	// Now is the clock.
	Now func() time.Time
}

// Globals are the flags every command accepts, before or after its words.
type Globals struct {
	Config       string
	Profile      string
	URL          string
	CAFile       string
	ServerName   string
	TokenFile    string
	JSON         bool
	Wait         bool
	WaitTimeout  time.Duration
	StallTimeout time.Duration
	Retry        int
	Timeout      time.Duration
	Yes          bool
	Quiet        bool
}

func (g *Globals) register(fs *flag.FlagSet) {
	fs.StringVar(&g.Config, "config", g.Config, "config file (default: the user config directory, kingres/cli.json; or KINGRES_CONFIG)")
	fs.StringVar(&g.Profile, "profile", g.Profile, "profile (cluster) to use (or KINGRES_PROFILE)")
	fs.StringVar(&g.URL, "url", g.URL, "server address, https://host:8091 (or KINGRES_URL)")
	fs.StringVar(&g.CAFile, "ca-file", g.CAFile, "PEM file with the CA that signed the server certificate (or KINGRES_CA_FILE)")
	fs.StringVar(&g.ServerName, "server-name", g.ServerName, "name to check the server certificate against (or KINGRES_SERVER_NAME)")
	fs.StringVar(&g.TokenFile, "token-file", g.TokenFile, "file with a bearer token (or KINGRES_TOKEN); overrides the stored login")
	fs.BoolVar(&g.JSON, "json", g.JSON, "print the answer of the server as JSON")
	fs.BoolVar(&g.Wait, "wait", g.Wait, "for a long operation: follow its task until it ends")
	fs.DurationVar(&g.WaitTimeout, "wait-timeout", g.WaitTimeout, "longest time --wait follows a task (the task goes on after it)")
	fs.DurationVar(&g.StallTimeout, "stall-timeout", g.StallTimeout, "end a transfer that moves no byte for this long (default 1m)")
	fs.IntVar(&g.Retry, "retry", g.Retry, "repeat a call this many times when the server answers 503 or 429 with Retry-After")
	fs.DurationVar(&g.Timeout, "request-timeout", g.Timeout, "longest time of one request (transfers are not limited)")
	fs.BoolVar(&g.Yes, "yes", g.Yes, "do not ask before an operation that destroys data")
	fs.BoolVar(&g.Quiet, "quiet", g.Quiet, "print no progress lines")
}

// Command is one command of the tree.
type Command struct {
	// Name is the words of the command: "database create".
	Name string
	// Short is the one line of the command list.
	Short string
	// Usage is the argument part of the usage line.
	Usage string
	// Ops are the operation ids the command calls; the coverage check reads them.
	Ops []string
	// Flags registers the flags of the command.
	Flags func(fs *flag.FlagSet)
	// Run runs the command with the positional arguments left after the flags.
	Run func(c *Ctx, args []string) error
	// Long is more text for the help of the command.
	Long string
}

// Ctx is what a running command works with.
type Ctx struct {
	App *App
	G   *Globals
	Ctx context.Context
	Cmd *Command

	cfg     *ConfigFile
	cfgPath string
	client  *Client
	conn    Conn
}

// Out is the standard output.
func (c *Ctx) Out() io.Writer { return c.App.Stdout }

// Infof writes a progress line to the standard error unless --quiet.
func (c *Ctx) Infof(format string, a ...any) {
	if !c.G.Quiet {
		fmt.Fprintf(c.App.Stderr, format+"\n", a...)
	}
}

func (a *App) env(k string) string {
	if a.Getenv != nil {
		return a.Getenv(k)
	}
	return os.Getenv(k)
}

func (a *App) terminal() bool { return a.IsTerminal != nil && a.IsTerminal() }

// Main runs the CLI with the process arguments (without the program name) and
// returns the exit code.
func Main(ctx context.Context, a *App, args []string) int {
	err := a.run(ctx, args)
	if err == nil {
		return ExitOK
	}
	var he helpRequested
	if errors.As(err, &he) {
		return ExitOK
	}
	var ee *ExitError
	if errors.As(err, &ee) && ee.Plain {
		fmt.Fprintln(a.Stderr, err.Error())
		return ee.Code
	}
	fmt.Fprintln(a.Stderr, "kingres-cli: "+err.Error())
	if errors.As(err, &ee) && ee.Code == ExitUsage {
		fmt.Fprintln(a.Stderr, "Use 'kingres-cli help' for the commands.")
	}
	return codeOf(err)
}

type helpRequested struct{}

func (helpRequested) Error() string { return "help" }

func (a *App) run(ctx context.Context, args []string) error {
	g := &Globals{WaitTimeout: 30 * time.Minute}
	cmds := Commands() //nolint:contextcheck // a command gets the context when it runs
	// Global flags before the command words.
	gfs := flag.NewFlagSet("kingres-cli", flag.ContinueOnError)
	gfs.SetOutput(io.Discard)
	g.register(gfs)
	var version bool
	gfs.BoolVar(&version, "version", false, "")
	if err := gfs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			a.printHelp(cmds)
			return helpRequested{}
		}
		return usagef("%v", err)
	}
	if version {
		fmt.Fprintf(a.Stdout, "kingres-cli %s\n", Version)
		return nil
	}
	rest := gfs.Args()
	if len(rest) == 0 || rest[0] == "help" {
		a.help(cmds, rest)
		return helpRequested{}
	}
	cmd, words := match(cmds, rest)
	if cmd == nil {
		if sub := group(cmds, rest[0]); len(sub) > 0 {
			a.printGroup(rest[0], sub)
			return usagef("%q needs one of its commands", rest[0])
		}
		return usagef("unknown command %q", strings.Join(rest, " "))
	}
	fs := flag.NewFlagSet(cmd.Name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	g.register(fs)
	if cmd.Flags != nil {
		cmd.Flags(fs)
	}
	pos, err := parseInterleaved(fs, rest[words:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			a.printCommand(cmd, fs)
			return helpRequested{}
		}
		return usagef("%s: %v", cmd.Name, err)
	}
	if g.WaitTimeout <= 0 {
		return usagef("--wait-timeout must be longer than zero (there is no wait without a limit; use a long one such as 24h)")
	}
	if g.Retry < 0 || g.StallTimeout < 0 || g.Timeout < 0 {
		return usagef("--retry, --stall-timeout and --request-timeout cannot be negative")
	}
	c := &Ctx{App: a, G: g, Ctx: ctx, Cmd: cmd}
	return cmd.Run(c, pos)
}

// parseInterleaved parses flags that stand between or after the positional
// arguments (the flag package stops at the first one). "--" ends the flags.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// match finds the command whose name is the longest prefix of the words.
func match(cmds []*Command, words []string) (*Command, int) {
	for n := 4; n >= 1; n-- {
		if len(words) < n {
			continue
		}
		name := strings.Join(words[:n], " ")
		for _, c := range cmds {
			if c.Name == name {
				return c, n
			}
		}
	}
	return nil, 0
}

func group(cmds []*Command, first string) []*Command {
	var out []*Command
	for _, c := range cmds {
		if strings.HasPrefix(c.Name, first+" ") {
			out = append(out, c)
		}
	}
	return out
}

func (a *App) help(cmds []*Command, rest []string) {
	if len(rest) > 1 {
		if cmd, _ := match(cmds, rest[1:]); cmd != nil {
			fs := flag.NewFlagSet(cmd.Name, flag.ContinueOnError)
			fs.SetOutput(io.Discard)
			(&Globals{}).register(fs)
			if cmd.Flags != nil {
				cmd.Flags(fs)
			}
			a.printCommand(cmd, fs)
			return
		}
		if sub := group(cmds, rest[1]); len(sub) > 0 {
			a.printGroup(rest[1], sub)
			return
		}
	}
	a.printHelp(cmds)
}

func (a *App) printHelp(cmds []*Command) {
	w := a.Stdout
	fmt.Fprintln(w, "kingres-cli: command-line client of the KingresDB REST API")
	fmt.Fprintln(w, "\nUsage: kingres-cli [global flags] COMMAND [arguments] [flags]")
	fmt.Fprintln(w, "\nCommands:")
	seen := map[string]bool{}
	var names []string
	for _, c := range cmds {
		first := strings.Fields(c.Name)[0]
		if !seen[first] {
			seen[first] = true
			names = append(names, first)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		sub := group(cmds, n)
		if len(sub) == 0 {
			for _, c := range cmds {
				if c.Name == n {
					fmt.Fprintf(w, "  %-14s %s\n", n, c.Short)
				}
			}
			continue
		}
		var words []string
		for _, c := range sub {
			words = append(words, strings.TrimPrefix(c.Name, n+" "))
		}
		fmt.Fprintf(w, "  %-14s %s\n", n, strings.Join(words, ", "))
	}
	fmt.Fprintln(w, "\n'kingres-cli help COMMAND' shows the arguments and flags of a command, 'kingres-cli help GROUP' lists a group.")
	fmt.Fprintln(w, "'kingres-cli api list' lists every operation of the REST API; 'kingres-cli api call' calls any of them.")
	fmt.Fprintln(w, "\nExit codes:")
	for _, e := range ExitCodes {
		fmt.Fprintf(w, "  %2d  %s\n", e.Code, e.Text)
	}
}

func (a *App) printGroup(name string, sub []*Command) {
	fmt.Fprintf(a.Stdout, "Commands of %q:\n", name)
	for _, c := range sub {
		fmt.Fprintf(a.Stdout, "  %-28s %s\n", c.Name, c.Short)
	}
}

func (a *App) printCommand(cmd *Command, fs *flag.FlagSet) {
	w := a.Stdout
	fmt.Fprintf(w, "Usage: kingres-cli %s %s\n\n%s\n", cmd.Name, cmd.Usage, cmd.Short)
	if cmd.Long != "" {
		fmt.Fprintf(w, "\n%s\n", cmd.Long)
	}
	fmt.Fprintln(w, "\nFlags:")
	printFlags(w, fs)
}

// printFlags lists the flags with two dashes, as the commands document them.
func printFlags(w io.Writer, fs *flag.FlagSet) {
	fs.VisitAll(func(f *flag.Flag) {
		name, usage := flag.UnquoteUsage(f)
		if fv, ok := f.Value.(*fval); ok {
			name = fv.kind
			if name == "bool" {
				name = ""
			}
		}
		if name == "value" {
			name = "VALUE"
		}
		line := "  --" + f.Name
		if name != "" {
			line += " " + name
		}
		fmt.Fprintf(w, "%s\n        %s\n", line, usage)
	})
}
