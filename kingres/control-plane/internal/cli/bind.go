// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"flag"
	"fmt"
	"strings"
)

// bound is a spec whose flags were registered on a flag set.
type bound struct {
	s          Spec
	vals       map[string]*fval
	secretFile string
	altFile    string
	data       string
	limit      *fval
	cursor     string
	all        bool
}

func (s Spec) hasBody() bool {
	if s.Secret != nil {
		return true
	}
	if len(s.Fixed) > 0 || s.SendBody {
		return true
	}
	for _, f := range s.Flags {
		if f.Body != "" {
			return true
		}
	}
	return false
}

// bind registers the flags of the spec.
func (s Spec) bind(fs *flag.FlagSet) *bound {
	b := &bound{s: s, vals: map[string]*fval{}, limit: &fval{kind: "int"}}
	for _, f := range s.Flags {
		v := &fval{kind: f.Kind}
		b.vals[f.Name] = v
		help := f.Help
		if f.Required {
			help += " (required)"
		}
		fs.Var(v, f.Name, help)
	}
	if s.Secret != nil {
		help := "file with the " + s.Secret.What + " ('-' is the standard input; or the environment variable " + s.Secret.Env + ")"
		if s.Secret.FileOnly {
			help = "file with the " + s.Secret.What + " ('-' is the standard input; the environment is not read)"
		}
		fs.StringVar(&b.secretFile, s.Secret.Flag, "", help)
		if a := s.Secret.Alt; a != nil {
			fs.StringVar(&b.altFile, a.Flag, "", "file with the "+a.What+" ('-' is the standard input; the environment is not read); instead of --"+s.Secret.Flag)
		}
	}
	if s.hasBody() {
		fs.StringVar(&b.data, "data", "", "JSON document for the request body, or @file ('@-' for standard input); the flags override its members")
	}
	if s.Paged {
		fs.Var(b.limit, "limit", "page size (1 to 500)")
		fs.StringVar(&b.cursor, "cursor", "", "continue after this cursor (the nextCursor of the last page)")
		fs.BoolVar(&b.all, "all", false, "follow every page")
	}
	return b
}

// request builds the request from the positional arguments and the flags.
func (b *bound) request(c *Ctx, args []string) (Request, error) {
	req, err := b.s.request(args, b.vals, b.data, c.App.Stdin)
	if err != nil {
		return req, err
	}
	if b.s.Paged {
		// whatever was given is sent, a 0 too: the server refuses what is outside 1 to 500
		if b.limit.set {
			if req.Query == nil {
				req.Query = map[string][]string{}
			}
			req.Query.Set("limit", b.limit.String())
		}
		if b.cursor != "" {
			if req.Query == nil {
				req.Query = map[string][]string{}
			}
			req.Query.Set("cursor", b.cursor)
		}
	}
	return req, nil
}

// confirmText fills the first argument into the question when it has a place for it.
// dryRun reports whether a request only checks: dryRun true in its query or at the top of its body.
func dryRun(req Request) bool {
	if req.Query.Get("dryRun") == "true" {
		return true
	}
	if m, ok := req.Body.(map[string]any); ok {
		if v, ok := m["dryRun"].(bool); ok && v {
			return true
		}
	}
	return false
}

func confirmText(format string, args []string) string {
	if strings.Contains(format, "%s") {
		return fmt.Sprintf(format, firstArg(args))
	}
	return format
}

// Command makes the command of a spec.
func (s Spec) Command() *Command {
	var usage []string
	for _, a := range s.Args {
		if a.Optional {
			usage = append(usage, "["+a.Name+"]")
		} else {
			usage = append(usage, a.Name)
		}
	}
	usage = append(usage, "[flags]")
	cmd := &Command{Name: s.Name, Short: s.Short, Long: s.Long, Usage: strings.Join(usage, " "), Ops: []string{s.Op}}
	var b *bound
	cmd.Flags = func(fs *flag.FlagSet) { b = s.bind(fs) }
	cmd.Run = func(c *Ctx, args []string) error {
		if s.Secret != nil && s.Secret.Alt != nil && b.altFile != "" && b.secretFile != "" {
			return usagef("--%s and --%s cannot be given together", s.Secret.Flag, s.Secret.Alt.Flag)
		}
		if s.Secret != nil && (b.secretFile == "-" || b.altFile == "-") && b.data == "@-" {
			return usagef("--data @- and --password-file - both read the standard input: give one of them a file")
		}
		req, err := b.request(c, args)
		if err != nil {
			return err
		}
		if sc := s.Secret; sc != nil && sc.Alt != nil && b.altFile != "" {
			v, err := c.readSecretMode(b.altFile, "", sc.Alt.What, true)
			if err != nil {
				return err
			}
			if req.Body == nil {
				req.Body = map[string]any{}
			}
			setPath(req.Body.(map[string]any), sc.Alt.Body, v)
		} else if sc != nil && (!sc.Optional || b.secretFile != "" || (!sc.FileOnly && c.App.env(sc.Env) != "")) {
			env := sc.Env
			if sc.FileOnly {
				env = ""
			}
			v, err := c.readSecretMode(b.secretFile, env, sc.What, sc.Strict)
			if err != nil {
				return err
			}
			if req.Body == nil {
				req.Body = map[string]any{}
			}
			setPath(req.Body.(map[string]any), sc.Body, v)
		}
		if s.Prepare != nil {
			if err := s.Prepare(c, args, &req); err != nil {
				return err
			}
		}
		// a request that only checks (dryRun=true, in the query or in the body) changes nothing: there is nothing to confirm
		if s.Confirm != "" && !dryRun(req) {
			if s.Explain != nil && !c.G.Yes && c.App.terminal() {
				text, err := s.Explain(c, args, req)
				if err != nil {
					return err
				}
				if text != "" {
					fmt.Fprintln(c.App.Stderr, text)
				}
			}
			if err := c.confirm(confirmText(s.Confirm, args)); err != nil {
				return err
			}
		}
		resp, err := c.Call(s.Op, req)
		if err != nil {
			return c.problem(err)
		}
		if b.all && s.Paged {
			if resp, err = c.followPages(s, req, resp); err != nil {
				return c.problem(err)
			}
		}
		return c.show(s, resp)
	}
	return cmd
}
