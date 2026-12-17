// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

// kvFlag collects repeated NAME=VALUE flags.
type kvFlag map[string]string

func (k kvFlag) String() string { return "" }
func (k kvFlag) Set(s string) error {
	n, v, ok := strings.Cut(s, "=")
	if !ok || n == "" {
		return fmt.Errorf("%q is not NAME=VALUE", s)
	}
	k[n] = v
	return nil
}

func versionCommand() *Command {
	return &Command{
		Name:  "version",
		Short: "print the version of kingres-cli",
		Run: func(c *Ctx, args []string) error {
			if c.G.JSON {
				fmt.Fprintf(c.Out(), "{\"version\":%q}\n", Version)
				return nil
			}
			fmt.Fprintf(c.Out(), "kingres-cli %s\n", Version)
			return nil
		},
	}
}

func apiListCommand() *Command {
	return &Command{
		Name:  "api list",
		Short: "list the operations of the REST API (the contract this build was made from)",
		Usage: "[filter]",
		Run: func(c *Ctx, args []string) error {
			covered := CoveredBy()
			ops := contract.Operations()
			sort.Slice(ops, func(i, j int) bool { return ops[i].ID < ops[j].ID })
			var rows []map[string]any
			for _, o := range ops {
				if len(args) > 0 && !strings.Contains(strings.ToLower(o.ID+" "+o.Path), strings.ToLower(args[0])) {
					continue
				}
				rows = append(rows, map[string]any{"operation": o.ID, "method": o.Method, "path": contract.BasePath + o.Path, "role": o.Role, "command": strings.Join(covered[o.ID], ", ")})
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
			renderList(c.Out(), items, []Col{{Head: "operation", Path: "operation"}, {Head: "method", Path: "method"}, {Head: "path", Path: "path"}, {Head: "role", Path: "role"}, {Head: "command", Path: "command"}})
			return nil
		},
	}
}

func apiCallCommand() *Command {
	var (
		path, query = kvFlag{}, kvFlag{}
		hdr         = kvFlag{}
		secretHdr   = kvFlag{}
		data, out   string
	)
	return &Command{
		Name:  "api call",
		Short: "call any operation of the REST API by its operation id",
		Usage: "OPERATION [--path NAME=VALUE]... [--query NAME=VALUE]... [--data JSON|@file]",
		Ops:   nil,
		Long: "This reaches every operation of the contract, also those that have no command of their own ('kingres-cli api list'\n" +
			"shows which have). The method, the path and the allowed query parameters come from the contract.\n" +
			"Example: kingres-cli api call getServer --path serverId=10.0.0.2",
		Flags: func(fs *flag.FlagSet) {
			path, query = kvFlag{}, kvFlag{}
			fs.Var(path, "path", "value of a path parameter, NAME=VALUE (repeat)")
			fs.Var(query, "query", "value of a query parameter, NAME=VALUE (repeat)")
			hdr, secretHdr = kvFlag{}, kvFlag{}
			fs.Var(hdr, "header", "a request header that is not a secret, NAME=VALUE (repeat)")
			fs.Var(secretHdr, "secret-header", "a request header whose value is a secret, NAME=FILE ('-' is the standard input), for example X-Setup-Token=token.txt")
			fs.StringVar(&data, "data", "", "JSON request body, or @file ('@-' is the standard input); never type a secret into it")
			fs.StringVar(&out, "out", "", "write the answer body to this file ('-' is the standard output) instead of printing it")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 1 {
				return usagef("api call takes one operation id (see 'kingres-cli api list')")
			}
			cl, err := c.Client()
			if err != nil {
				return err
			}
			op, err := cl.Operation(args[0])
			if err != nil {
				return usagef("%v", err)
			}
			req := Request{Path: path, Header: map[string]string{}}
			for k, v := range hdr {
				if err := checkHeaderName(k); err != nil {
					return err
				}
				req.Header[k] = v
			}
			for k, file := range secretHdr {
				if err := checkHeaderName(k); err != nil {
					return err
				}
				v, err := c.readSecret(file, "", "value of the header "+k)
				if err != nil {
					return err
				}
				req.Header[k] = v
			}
			if len(query) > 0 {
				req.Query = url.Values{}
				for k, v := range query {
					req.Query.Set(k, v)
				}
			}
			if data != "" {
				raw, err := readAtFile(data, c.App.Stdin)
				if err != nil {
					return err
				}
				var body any
				if err := json.Unmarshal(raw, &body); err != nil {
					return usagef("--data is not JSON: %v", err)
				}
				if body == nil {
					return usagef("--data is not a JSON document (null is not one)")
				}
				req.Body = body
			}
			// The commands ask before a change that destroys or changes trust; the raw call asks when the operation
			// may change the cluster (not a GET or HEAD, not a dry run), so that it is not the way around the question.
			// It is one of the commands that asked nothing before release 0.5.2, so without a terminal it warns.
			if apiCallMayChange(op.Method) && !dryRun(req) {
				if err := c.confirmOrWarn("call " + op.ID + " (" + op.Method + " " + op.Path + "), which may change the cluster"); err != nil {
					return err
				}
			}
			resp, err := cl.Do(c.Ctx, args[0], req)
			if err != nil {
				return c.problem(err)
			}
			defer resp.Body.Close()
			if out != "" {
				return copyOut(c, resp.Body, out)
			}
			b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
			if err != nil {
				return exitf(ExitConnect, "reading the answer: %v", err)
			}
			if len(b) > maxBody {
				return exitf(ExitFailure, "the answer is larger than %d MiB; write it to a file with --out", maxBody>>20)
			}
			r := &Response{Status: resp.StatusCode, Header: resp.Header, Body: b}
			if r.Status == 202 {
				return c.showTask(r)
			}
			if !strings.Contains(resp.Header.Get("Content-Type"), "json") && len(b) > 0 {
				io.WriteString(c.Out(), sanitize(string(b))) //nolint:errcheck // text from the server never carries control characters to the terminal; use --out for bytes
				return nil
			}
			if len(bytes.TrimSpace(b)) == 0 {
				if !c.G.JSON {
					fmt.Fprintf(c.Out(), "HTTP %d\n", r.Status)
				}
				return nil
			}
			writeJSON(c.Out(), b)
			return nil
		},
	}
}

// checkHeaderName refuses the headers that the client sets itself or that would change what is sent.
func checkHeaderName(k string) error {
	switch strings.ToLower(k) {
	case "authorization", "host", "content-length", "transfer-encoding", "cookie", "connection", "":
		return usagef("the header %q cannot be set (the sign-in decides who calls)", k)
	}
	if strings.ContainsAny(k, " :\r\n") {
		return usagef("%q is not a header name", k)
	}
	return nil
}

func copyOut(c *Ctx, r io.Reader, out string) error {
	if out == "-" {
		_, err := io.Copy(c.Out(), r)
		return err
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the operator names the file
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(out)
		return exitf(ExitConnect, "writing %s: %v", out, err)
	}
	return f.Close()
}

func taskWaitCommand() *Command {
	return &Command{
		Name:  "task wait",
		Short: "follow a task until it ends (done, failed or paused)",
		Usage: "TASK-ID",
		Ops:   []string{"getTask"},
		Long:  "Exit code 0 when the task is done, 10 when it failed or is paused, 11 when --wait-timeout (default 30m) ran out.",
		Run: func(c *Ctx, args []string) error {
			if len(args) != 1 {
				return usagef("task wait takes one task id")
			}
			return c.waitAndShow(args[0])
		},
	}
}

// apiCallMayChange reports whether a call by this method may change the cluster: every method but GET and HEAD.
func apiCallMayChange(method string) bool {
	switch strings.ToUpper(method) {
	case "GET", "HEAD", "":
		return false
	}
	return true
}
