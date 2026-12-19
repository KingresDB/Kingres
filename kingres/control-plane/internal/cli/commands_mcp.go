// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/mcpserver"
)

// The commands of the MCP server (docs/guide/mcp.md). "mcp serve" speaks the Model Context Protocol on the standard input and output,
// so that an AI agent can work with the cluster as the signed-in person; "mcp operations" shows, without a server, what a policy offers;
// "mcp config" prints the entry an MCP client needs.

// listFlag collects a list given as repeated flags or comma-separated values.
type listFlag []string

func (l *listFlag) String() string { return strings.Join(*l, ",") }
func (l *listFlag) Set(s string) error {
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}

// mcpPolicyFlags are the flags that make a policy; serve, operations and config share them.
type mcpPolicyFlags struct {
	access, confirm    string
	requireHuman       bool
	allow, deny        listFlag
	secretDir          string
	allowInlineSecrets bool
	callsPerMinute     int
	maxAnswerBytes     int
	log                string
	includeNotOffered  bool
}

func (f *mcpPolicyFlags) register(fs *flag.FlagSet, serve bool) {
	*f = mcpPolicyFlags{}
	fs.StringVar(&f.access, "access", "read", "the most the agent may do, below the role of the sign-in: read (only reads), operate (also the changes that need at most kingres_ops) or admin (everything the role may)")
	fs.StringVar(&f.confirm, "confirm", "destructive", "which calls need a confirmation: destructive (data, access, trust), writes (every change) or none")
	fs.BoolVar(&f.requireHuman, "require-human", true, "refuse a call that needs a confirmation when the MCP client cannot ask the person (no MCP elicitation); --require-human=false accepts instead a one-time token the agent sends back, which the agent can do without asking anyone")
	fs.Var(&f.allow, "allow", "offer only these operations (ids or patterns such as 'list*'; repeat or separate with commas)")
	fs.Var(&f.deny, "deny", "never offer these operations (ids or patterns); wins over --allow")
	fs.StringVar(&f.secretDir, "secret-dir", "", "the directory whose files the agent may name as {\"$secret\": \"FILE\"} for a password or a key (files 0600)")
	fs.BoolVar(&f.allowInlineSecrets, "allow-inline-secrets", false, "accept a password or key written in the arguments of the agent (it is then in the agent's transcript)")
	fs.IntVar(&f.callsPerMinute, "calls-per-minute", 60, "the most REST calls the agent may make in a minute")
	fs.IntVar(&f.maxAnswerBytes, "max-answer-bytes", 256<<10, "answers longer than this are cut")
	if serve {
		fs.StringVar(&f.log, "log", "", "append one JSON line per tool call (the tool, the operation, the outcome; never an argument) to this file")
	} else {
		fs.BoolVar(&f.includeNotOffered, "all", false, "also list the operations that are not offered, with the reason")
	}
}

func (f *mcpPolicyFlags) policy() (mcpserver.Policy, error) {
	access, err := mcpserver.ParseAccess(f.access)
	if err != nil {
		return mcpserver.Policy{}, usagef("--access: %v", err)
	}
	confirm, err := mcpserver.ParseConfirm(f.confirm)
	if err != nil {
		return mcpserver.Policy{}, usagef("--confirm: %v", err)
	}
	if f.callsPerMinute < 1 || f.callsPerMinute > 6000 {
		return mcpserver.Policy{}, usagef("--calls-per-minute must be 1 to 6000")
	}
	if f.maxAnswerBytes < 4096 {
		return mcpserver.Policy{}, usagef("--max-answer-bytes must be at least 4096")
	}
	dir := f.secretDir
	if dir != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return mcpserver.Policy{}, usagef("--secret-dir: %v", err)
		}
		st, err := os.Stat(abs)
		if err != nil || !st.IsDir() {
			return mcpserver.Policy{}, usagef("--secret-dir %s is not a directory", dir)
		}
		dir = abs
	}
	p := mcpserver.Policy{Access: access, Confirm: confirm, RequireHuman: f.requireHuman, Allow: f.allow, Deny: f.deny, SecretDir: dir,
		AllowInlineSecrets: f.allowInlineSecrets, CallsPerMinute: f.callsPerMinute, MaxAnswerBytes: f.maxAnswerBytes}
	if err := p.Validate(); err != nil {
		return mcpserver.Policy{}, usagef("%v", err)
	}
	return p, nil
}

// args returns the flags again, for the entry of an MCP client.
func (f *mcpPolicyFlags) args() []string {
	out := []string{"--access", f.access, "--confirm", f.confirm}
	if !f.requireHuman {
		out = append(out, "--require-human=false")
	}
	for _, a := range f.allow {
		out = append(out, "--allow", a)
	}
	for _, d := range f.deny {
		out = append(out, "--deny", d)
	}
	if f.secretDir != "" {
		abs, err := filepath.Abs(f.secretDir)
		if err != nil {
			abs = f.secretDir
		}
		out = append(out, "--secret-dir", abs)
	}
	if f.allowInlineSecrets {
		out = append(out, "--allow-inline-secrets")
	}
	if f.callsPerMinute != 60 {
		out = append(out, "--calls-per-minute", fmt.Sprint(f.callsPerMinute))
	}
	if f.maxAnswerBytes != 256<<10 {
		out = append(out, "--max-answer-bytes", fmt.Sprint(f.maxAnswerBytes))
	}
	return out
}

// mcpBackend calls the operations with the client of kingres-cli, which holds the token, checks every call against the contract and
// sends the token only to the server that issued it.
type mcpBackend struct{ cl *Client }

func (b mcpBackend) Call(ctx context.Context, id string, r mcpserver.Request) (*mcpserver.Answer, error) {
	req := Request{Path: r.Path, Query: r.Query}
	if r.Body != nil {
		req.Body = r.Body
	}
	resp, err := b.cl.Call(ctx, id, req)
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) {
			return nil, &mcpserver.CallError{Status: ae.Status, Problem: json.RawMessage(ae.Raw), Message: ae.Short()}
		}
		return nil, err
	}
	return &mcpserver.Answer{Status: resp.Status, ContentType: resp.Header.Get("Content-Type"), Location: resp.Location(), Body: resp.Body}, nil
}

func mcpCommands() []*Command {
	var serveF, opsF, cfgF mcpPolicyFlags
	serve := &Command{
		Name:  "mcp serve",
		Short: "run the MCP server for AI agents on the standard input and output, as the signed-in role",
		Usage: "[--access read|operate|admin] [--confirm destructive|writes|none] [--require-human=false] [--allow OPS] [--deny OPS] [--secret-dir DIR] [--log FILE]",
		Long: "The Model Context Protocol server: an MCP client (an AI agent) starts it and talks to it on the standard input and output; it opens no port. " +
			"The agent works through the REST API with the sign-in of this profile (kingres-cli login, --token-file or KINGRES_TOKEN) and never holds the token. " +
			"kingresd checks the role of the sign-in on every call and audits it; --access, --allow and --deny narrow what the agent is offered further. " +
			"A call that changes the cluster (all but the few that only plan, preview or check inside the cluster, or add a copy) needs a confirmation of the person through the MCP client (MCP elicitation); " +
			"a client that cannot ask is refused such calls, unless --require-human=false, which accepts a one-time token the agent sends back. " +
			"Passwords and keys are not written by the agent: it names a file of --secret-dir. See docs/guide/mcp.md.",
		Flags: func(fs *flag.FlagSet) { serveF.register(fs, true) },
		Run: func(c *Ctx, args []string) error {
			if len(args) > 0 {
				return usagef("mcp serve takes no arguments")
			}
			p, err := serveF.policy()
			if err != nil {
				return err
			}
			cl, err := c.Client()
			if err != nil {
				return err
			}
			if c.conn.Token == "" {
				return exitf(ExitAuth, "the MCP server needs a sign-in: run 'kingres-cli login' (or give --token-file or KINGRES_TOKEN)")
			}
			var log io.Writer
			if serveF.log != "" {
				f, err := os.OpenFile(serveF.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // the operator names the file
				if err != nil {
					return exitf(ExitFailure, "--log: %v", err)
				}
				defer f.Close()
				// A log that was there already is made the owner's alone too (it names the operations and the secret files).
				if err := protectConfigFile(f); err != nil {
					return exitf(ExitFailure, "--log: %v", err)
				}
				log = f
			}
			s, err := mcpserver.New(mcpserver.Options{Policy: p, Backend: mcpBackend{cl: cl}, Version: Version, ServerURL: c.conn.URL, Log: log})
			if err != nil {
				return exitf(ExitFailure, "%v", err)
			}
			for _, pat := range p.UnmatchedPatterns() {
				c.Infof("warning: the pattern %q of --allow or --deny matches no operation, so it protects nothing", pat)
			}
			c.Infof("kingres MCP server: %s as the profile's sign-in, access %s, confirm %s; reading MCP on the standard input", c.conn.URL, p.Access, p.Confirm)
			if err := s.Serve(c.Ctx, c.App.Stdin, c.App.Stdout); err != nil {
				return exitf(ExitFailure, "the MCP connection failed: %v", err)
			}
			return nil
		},
	}
	ops := &Command{
		Name:  "mcp operations",
		Short: "list the operations an MCP agent is offered under a policy (no server is asked)",
		Usage: "[--access read|operate|admin] [--confirm ...] [--allow OPS] [--deny OPS] [--all]",
		Long:  "Shows what 'mcp serve' with the same flags offers, before the role of the sign-in narrows it, and which calls need a confirmation.",
		Flags: func(fs *flag.FlagSet) { opsF.register(fs, false) },
		Run: func(c *Ctx, args []string) error {
			if len(args) > 0 {
				return usagef("mcp operations takes no arguments")
			}
			p, err := opsF.policy()
			if err != nil {
				return err
			}
			offers, err := mcpserver.Offers(p)
			if err != nil {
				return exitf(ExitFailure, "%v", err)
			}
			var rows []map[string]any
			n := 0
			for _, o := range offers {
				if o.Offered {
					n++
				} else if !opsF.includeNotOffered {
					continue
				}
				rows = append(rows, map[string]any{"operation": o.Operation.ID, "method": o.Operation.Method, "path": contract.BasePath + o.Operation.Path,
					"role": o.Operation.Role, "offered": o.Offered, "confirm": o.NeedsConfirmation, "destroys": o.Destroys, "why": o.Why, "summary": o.Summary})
			}
			if c.G.JSON {
				b, _ := json.Marshal(rows)
				writeJSON(c.Out(), b)
				return nil
			}
			items := make([]any, len(rows))
			for i, r := range rows {
				items[i] = r
			}
			renderList(c.Out(), items, []Col{{Head: "operation", Path: "operation"}, {Head: "method", Path: "method"}, {Head: "role", Path: "role"},
				{Head: "offered", Path: "offered"}, {Head: "confirm", Path: "confirm"}, {Head: "why not", Path: "why"}})
			c.Infof("%d of %d operations offered with --access %s; the role of the sign-in narrows them further", n, len(offers), p.Access)
			return nil
		},
	}
	cfg := &Command{
		Name:  "mcp config",
		Short: "print the entry that registers this MCP server in an MCP client (JSON)",
		Usage: "[policy flags of mcp serve]",
		Long: "Prints {\"mcpServers\": {\"kingres\": {...}}} with the path of this program and the flags given, for the configuration of an MCP client " +
			"(for example .mcp.json of Claude Code, or the file of another client). The profile, the URL and the token file given to this command are passed on; no token is written.",
		Flags: func(fs *flag.FlagSet) { cfgF.register(fs, false) },
		Run: func(c *Ctx, args []string) error {
			if len(args) > 0 {
				return usagef("mcp config takes no arguments")
			}
			if _, err := cfgF.policy(); err != nil {
				return err
			}
			exe, err := os.Executable()
			if err != nil {
				exe = "kingres-cli"
			}
			var a []string
			if c.G.Config != "" {
				abs, _ := filepath.Abs(c.G.Config)
				a = append(a, "--config", abs)
			} else if env := c.App.env("KINGRES_CONFIG"); env != "" {
				// the client that starts the server does not have this environment
				abs, _ := filepath.Abs(env)
				a = append(a, "--config", abs)
			}
			if c.G.Profile != "" {
				a = append(a, "--profile", c.G.Profile)
			} else if c.G.URL == "" {
				// The profile in use now is written into the entry: without it the MCP server would take whichever profile is
				// current when the client starts it, and a later 'kingres-cli login' of another cluster or role would make
				// the agent act there.
				if cf, _, err := c.loadConfig(); err == nil {
					if name := cf.ProfileName("", c.App.env); cf.Profiles[name].URL != "" {
						a = append(a, "--profile", name)
					}
				}
			}
			if c.G.URL != "" {
				a = append(a, "--url", c.G.URL)
			}
			if c.G.CAFile != "" {
				abs, _ := filepath.Abs(c.G.CAFile)
				a = append(a, "--ca-file", abs)
			}
			if c.G.TokenFile != "" {
				abs, _ := filepath.Abs(c.G.TokenFile)
				a = append(a, "--token-file", abs)
			}
			a = append(a, "mcp", "serve")
			a = append(a, cfgF.args()...)
			b, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{"kingres": map[string]any{"type": "stdio", "command": exe, "args": a}}}, "", "  ")
			fmt.Fprintln(c.Out(), string(b))
			return nil
		},
	}
	return []*Command{serve, ops, cfg}
}
