// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// setList collects repeated --set flags of the configuration commands.
type setList []string

func (s *setList) String() string     { return strings.Join(*s, ";") }
func (s *setList) Set(v string) error { *s = append(*s, v); return nil }

// parseConfigItem reads LEVEL[@SCOPE]:NAME=VALUE. The scope (a server group, a
// server id or a database name) may contain colons (an IPv6 address): the name of a
// parameter never does, so the last colon before "=" ends the scope.
func parseConfigItem(s string) (map[string]any, error) {
	left, value, ok := strings.Cut(s, "=")
	if !ok {
		return nil, usagef("%q is not LEVEL[@SCOPE]:NAME=VALUE", s)
	}
	i := strings.LastIndex(left, ":")
	if i < 0 {
		return nil, usagef("%q is not LEVEL[@SCOPE]:NAME=VALUE (the colon before the parameter name is missing)", s)
	}
	levelScope, name := left[:i], left[i+1:]
	level, scope, hasScope := strings.Cut(levelScope, "@")
	switch level {
	case "cluster":
		if hasScope {
			return nil, usagef("%q: the cluster level has no scope", s)
		}
	case "serverGroup", "server", "database":
		if !hasScope || scope == "" {
			return nil, usagef("%q: level %s needs @SCOPE", s, level)
		}
	default:
		return nil, usagef("%q: the level is cluster, serverGroup, server or database", s)
	}
	if name == "" {
		return nil, usagef("%q: the parameter name is empty", s)
	}
	// An empty value removes the setting at that level: the contract takes null for that (an empty string would be
	// validated as a value, and fails for an enum parameter).
	var wire any = value
	if value == "" {
		wire = nil
	}
	item := map[string]any{"level": level, "name": name, "value": wire}
	if hasScope {
		item["scopeId"] = scope
	}
	return item, nil
}

func configCommands() []*Command {
	mk := func(name, short, op string) *Command {
		var sets setList
		var revision int
		var data string
		return &Command{
			Name:  name,
			Short: short,
			Usage: "--set LEVEL[@SCOPE]:NAME=VALUE [--set ...] [flags]",
			Ops:   []string{op},
			Long: "A change is LEVEL[@SCOPE]:NAME=VALUE, for example\n" +
				"  --set cluster:max_connections=200\n" +
				"  --set server@10.0.0.2:work_mem=64MB\n" +
				"  --set database@sales:statement_timeout=30s\n" +
				"Levels: cluster, serverGroup, server, database. A value of the empty string removes the setting at that level.\n" +
				"--data takes the whole request as JSON instead (changes and expectedRevision).",
			Flags: func(fs *flag.FlagSet) {
				sets, revision, data = nil, 0, ""
				fs.Var(&sets, "set", "a change, LEVEL[@SCOPE]:NAME=VALUE (repeat)")
				fs.IntVar(&revision, "expected-revision", 0, "refuse when the configuration has a revision other than this one")
				fs.StringVar(&data, "data", "", "the request as JSON, or @file")
			},
			Run: func(c *Ctx, args []string) error {
				if len(args) != 0 {
					return usagef("%s takes no arguments", name)
				}
				body := map[string]any{}
				if data != "" {
					raw, err := readAtFile(data, c.App.Stdin)
					if err != nil {
						return err
					}
					if err := json.Unmarshal(raw, &body); err != nil {
						return usagef("--data is not a JSON object: %v", err)
					}
				}
				if len(sets) > 0 {
					items := []any{}
					for _, s := range sets {
						it, err := parseConfigItem(s)
						if err != nil {
							return err
						}
						items = append(items, it)
					}
					body["changes"] = items
				}
				if revision != 0 {
					body["expectedRevision"] = revision
				}
				if _, ok := body["changes"]; !ok {
					return usagef("%s needs at least one --set", name)
				}
				resp, err := c.Call(op, Request{Body: body})
				if err != nil {
					return c.problem(err)
				}
				return c.show(Spec{Name: name, Op: op}, resp)
			},
		}
	}
	return []*Command{
		mk("config preview", "show what a configuration change would do, without applying it", "previewConfigChange"),
		mk("config apply", "apply a configuration change on the servers", "applyConfigChange"),
		configReadyCommand(),
	}
}

// parseKey reads COLUMN=VALUE of a primary key: a number or a JSON literal is
// taken as such, anything else as text; a JSON string in quotes forces text.
func parseKey(s string) (string, any, error) {
	k, v, ok := strings.Cut(s, "=")
	if !ok || k == "" {
		return "", nil, usagef("%q is not COLUMN=VALUE", s)
	}
	var j any
	d := json.NewDecoder(strings.NewReader(v))
	d.UseNumber()
	if err := d.Decode(&j); err == nil && !d.More() {
		switch j.(type) {
		case json.Number, bool, string:
			return k, j, nil
		}
	}
	return k, v, nil
}

func ledgerProofCommand() *Command {
	var (
		schema, table, out, op string
		force                  bool
		txID                   int
		keys                   setList
	)
	return &Command{
		Name:  "ledger proof",
		Short: "export an inclusion proof of a row, as the JSON document that kingres-verify checks",
		Usage: "DATABASE --schema S --table T --key COLUMN=VALUE [--key ...] [--out FILE [--force]]",
		Ops:   []string{"createInclusionProof"},
		Long:  "The proof goes to the standard output or to --out (a file that must not exist yet unless you give --force, which replaces it). Check it with kingres-verify.",
		Flags: func(fs *flag.FlagSet) {
			schema, table, out, op, txID, keys, force = "", "", "", "", 0, nil, false
			fs.StringVar(&schema, "schema", "", "schema of the table (required)")
			fs.StringVar(&table, "table", "", "table (required)")
			fs.Var(&keys, "key", "a column of the primary key, COLUMN=VALUE (repeat)")
			fs.StringVar(&op, "op", "", "I (the insert, default) or D (the delete)")
			fs.IntVar(&txID, "ledger-tx-id", 0, "the ledger transaction of the version of the row")
			fs.StringVar(&out, "out", "", "write the proof to this file")
			fs.BoolVar(&force, "force", false, "with --out: replace the file if it exists")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 1 || schema == "" || table == "" || len(keys) == 0 {
				return usagef("ledger proof takes DATABASE, --schema, --table and at least one --key")
			}
			pk := map[string]any{}
			for _, k := range keys {
				n, v, err := parseKey(k)
				if err != nil {
					return err
				}
				pk[n] = v
			}
			body := map[string]any{"schema": schema, "table": table, "primaryKey": pk}
			if op != "" {
				body["op"] = op
			}
			if txID != 0 {
				body["ledgerTxId"] = txID
			}
			resp, err := c.Call("createInclusionProof", Request{Path: map[string]string{"databaseName": args[0]}, Body: body})
			if err != nil {
				return c.problem(err)
			}
			if out != "" {
				b := bytes.TrimSpace(resp.Body)
				if err := writeNewFile(out, append(b, '\n'), force); err != nil {
					return err
				}
				c.Infof("proof written to %s", out)
				return nil
			}
			writeJSON(c.Out(), resp.Body)
			return nil
		},
	}
}

func queryCommand() *Command {
	var (
		db, file string
		limit    int
		timeout  int
	)
	return &Command{
		Name:  "query",
		Short: "run one SQL statement as the signed-in role (the query workbench of the console)",
		Usage: "--database DB [SQL | --file FILE]",
		Ops:   []string{"executeQuery"},
		Long:  "The statement runs with the privileges of the role that is signed in. Without SQL and --file it is read from the standard input.",
		Flags: func(fs *flag.FlagSet) {
			db, file, limit, timeout = "", "", 0, 0
			fs.StringVar(&db, "database", "", "database to run in (required)")
			fs.StringVar(&file, "file", "", "file with the statement ('-' is the standard input)")
			fs.IntVar(&limit, "row-limit", 0, "most rows to return (default 1000)")
			fs.IntVar(&timeout, "timeout-ms", 0, "statement timeout in milliseconds (default 30000)")
		},
		Run: func(c *Ctx, args []string) error {
			if db == "" {
				return usagef("query needs --database")
			}
			var sql string
			switch {
			case len(args) == 1 && file == "":
				sql = args[0]
			case len(args) == 0:
				var err error
				sql, err = readStatement(c, file)
				if err != nil {
					return err
				}
			default:
				return usagef("query takes one SQL statement or --file")
			}
			body := map[string]any{"database": db, "sql": sql}
			if limit != 0 {
				body["rowLimit"] = limit
			}
			if timeout != 0 {
				body["timeoutMs"] = timeout
			}
			resp, err := c.Call("executeQuery", Request{Body: body})
			if err != nil {
				return c.problem(err)
			}
			if c.G.JSON {
				writeJSON(c.Out(), resp.Body)
				return nil
			}
			v, err := decode(resp.Body)
			m, _ := v.(map[string]any)
			if err != nil || m == nil {
				return exitf(ExitFailure, "the answer is not a query result")
			}
			cols, _ := m["columns"].([]any)
			rows, _ := m["rows"].([]any)
			head := make([]string, len(cols))
			for i, col := range cols {
				// The name of a column is the one the statement gave it: "MixedCase" and "mixedcase" are two columns in SQL.
				head[i] = cell(lookup(col, "name"), "")
			}
			if len(head) > 0 {
				out := make([][]string, len(rows))
				for i, r := range rows {
					rr, _ := r.([]any)
					out[i] = make([]string, len(head))
					for j := range head {
						if j < len(rr) {
							out[i][j] = cell(rr[j], "")
						}
					}
				}
				printTable(c.Out(), head, out)
			}
			fmt.Fprintf(c.Out(), "%s (%s rows, %s ms)", cell(m["commandTag"], ""), cell(m["rowCount"], ""), cell(m["durationMs"], ""))
			if t, _ := m["truncated"].(bool); t {
				fmt.Fprint(c.Out(), "; truncated: raise --row-limit")
			}
			fmt.Fprintln(c.Out())
			return nil
		},
	}
}

func readStatement(c *Ctx, file string) (string, error) {
	var b []byte
	var err error
	switch file {
	case "":
		return "", usagef("give the statement as an argument, with --file, or with --file -")
	case "-":
		var buf bytes.Buffer
		_, err = buf.ReadFrom(c.App.Stdin)
		b = buf.Bytes()
	default:
		b, err = os.ReadFile(file) //nolint:gosec // the operator names the file
	}
	if err != nil {
		return "", exitf(ExitFailure, "%v", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// writeNewFile writes data to a file that must not exist yet (O_EXCL, so an existing file or a
// symlink in its place is never overwritten or followed). With force an existing file is replaced:
// the data is written to a new file next to it and renamed over it, so a symlink in its place is
// replaced and not followed, and a failed write leaves the old file as it was.
func writeNewFile(path string, data []byte, force bool) error {
	if force {
		return replaceFile(path, data)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // a proof is public
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return exitf(ExitFailure, "%s exists: choose another file or use --force to replace it", path)
		}
		return exitf(ExitFailure, "%v", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return exitf(ExitFailure, "writing %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return exitf(ExitFailure, "writing %s: %v", path, err)
	}
	return nil
}

func replaceFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".kingres-proof-*")
	if err != nil {
		return exitf(ExitFailure, "%v", err)
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = os.Remove(name)
		return exitf(ExitFailure, "writing %s: %v", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		return fail(err)
	}
	if err := os.Chmod(name, 0o644); err != nil { //nolint:gosec // a proof is public
		return fail(err)
	}
	if err := os.Rename(name, path); err != nil {
		return fail(err)
	}
	return nil
}
