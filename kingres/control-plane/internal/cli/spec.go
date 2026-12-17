// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// ArgKind says what a positional argument fills.
type ArgKind string

const (
	// ArgDatabase is a database name (path parameter databaseName).
	ArgDatabase ArgKind = "database"
	// ArgSchema is "database/schema".
	ArgSchema ArgKind = "schema"
	// ArgTable is "database/schema.table", the form task subjects use.
	ArgTable ArgKind = "table"
)

// ArgSpec is a positional argument.
type ArgSpec struct {
	// Name is shown in the usage line.
	Name string
	// Path is the path parameter it fills, for a plain argument.
	Path string
	// Body is the dotted body member it fills (instead of a path parameter).
	Body string
	// Query is the query parameter it fills.
	Query string
	// AlsoQuery repeats the value as this query parameter (the confirmation of a drop).
	AlsoQuery string
	// AlsoBody repeats the value as this dotted body member (the typed confirmation of a going back, or of an operation that wants the name typed again).
	AlsoBody string
	// Kind is set for the compound references.
	Kind ArgKind
	// Optional arguments may be left out.
	Optional bool
}

// FlagSpec is a flag of a command that fills a query parameter or a body member.
type FlagSpec struct {
	Name string
	// Query is the query parameter the flag fills, or Body the dotted body member.
	Query, Body string
	// Kind is "string", "int", "float", "bool", "booltext" (a flag that takes true or false as its value, --changed true,
	// checked and sent as true or false), "list" (comma separated or repeated),
	// "intlist", "truncatemap" (repeated SCHEMA.TABLE=inherit|block|apply; the member is a list of objects), "json" (the value is a JSON document or @file), "text" (a string, or @file or @- to read it, spaces at both ends cut), "file" (the value is the path of a text file, or - for the standard input;
	// the member is the text of the file), "jsonfile" (the value is the path of a JSON file, or - for the standard input, never the JSON itself: for credentials) or "duration" (a Go duration such as 24h; the member is the whole seconds).
	Kind string
	Help string
	// Required flags must be given.
	Required bool
}

// Spec describes a command that calls one operation.
type Spec struct {
	Name  string
	Short string
	Long  string
	Op    string
	Args  []ArgSpec
	Flags []FlagSpec
	// Fixed members of the body (a method name that the command stands for).
	Fixed map[string]any
	// SendBody sends a body (an empty object) even when no member is given.
	SendBody bool
	// Confirm, when set, is the phrase of the question before a destroying call
	// ("drop the database %s", filled with the first argument).
	Confirm string
	// Soft is set on the commands that asked nothing before release 0.5.2: without a terminal and without --yes they
	// go on and print a warning (from release 0.6.0 they refuse like the others).
	Soft bool
	// NeedBody refuses the command when neither a flag nor --data gives a member (the server would answer 400 or 415).
	NeedBody bool
	// Explain, when set, returns what is said before the question (with a terminal and without --yes): it may call the server (the plan of a going back, whose per-method
	// loss text is printed before the operator confirms).
	Explain func(c *Ctx, args []string, req Request) (string, error)
	// Prepare, when set, runs after the request is built and before the question: it may complete the body from the server (the setting that a replacing request keeps
	// when it is not given). An error ends the command.
	Prepare func(c *Ctx, args []string, req *Request) error
	// Cols are the columns of a list or the rows of a detail view.
	Cols []Col
	// Detail, when set, prints a detail answer (an object, not a list) instead of the generic view; --json is not affected.
	Detail func(w io.Writer, obj map[string]any)
	// Items is the member that holds the list in the answer: "items" for a list answer.
	Items string
	// Paged adds --limit, --cursor and --all.
	Paged bool
	// Async marks an operation that answers 202 with a task (every operation does that
	// by itself, the mark only adds the --wait text to the help).
	Async bool
	// Done is printed when the call succeeds without a body (default "done").
	Done string
	// Secret is a body member that is read from a file, an environment variable or a prompt, never from an argument.
	Secret *SecretSpec
	// Verdict, when set, is asked with the answer (an object) after it was shown, in JSON mode too: a non-nil error ends the command with its exit code
	// (the answer of a check that says no).
	Verdict func(obj map[string]any) error
}

// SecretSpec describes a secret member of the request body.
type SecretSpec struct {
	// Flag is the name of the flag that names the file ('-' is the standard input).
	Flag string
	// Env is the environment variable that holds the secret when no file is given.
	Env string
	// Body is the dotted body member.
	Body string
	// What names the secret in messages ("setup token").
	What string
	// Optional: no file and no variable means no member (no prompt is made).
	Optional bool
	// FileOnly never reads the secret from the environment: a variable that is set for another command must not change what this one sends.
	FileOnly bool
	// Strict refuses a file whose mode is wider than 0600 (the password of a service account that stays in clear text in an access file: phase 16). The file
	// '-' (the standard input) has no mode.
	Strict bool
	// Alt is another secret member that replaces this one when its file flag is given (a ready SCRAM verifier instead of a password). It is read from
	// a file only ('-' is the standard input); both flags together are refused.
	Alt *SecretSpec
}

// fval is a flag value that remembers whether it was set.
type fval struct {
	kind string
	set  bool
	raw  []string
}

func (f *fval) String() string { return strings.Join(f.raw, ",") }
func (f *fval) IsBoolFlag() bool {
	return f.kind == "bool" || f.kind == "negbool"
}
func (f *fval) Set(s string) error {
	switch f.kind {
	case "int":
		if _, err := strconv.ParseInt(s, 10, 64); err != nil {
			return fmt.Errorf("%q is not an integer", s)
		}
	case "float":
		// NaN and the infinities parse, but JSON has no way to write them
		if v, err := strconv.ParseFloat(s, 64); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("%q is not a number", s)
		}
	case "bool", "booltext":
		if _, err := strconv.ParseBool(s); err != nil {
			return fmt.Errorf("%q is not true or false", s)
		}
	case "negbool":
		b, err := strconv.ParseBool(s)
		if err != nil {
			return fmt.Errorf("%q is not true or false", s)
		}
		// the flag turns a default of true off: --no-keep-before gives false, --no-keep-before=false gives true
		s = strconv.FormatBool(!b)
	case "duration":
		if _, err := parseSeconds(s); err != nil {
			return err
		}
	case "intlist":
		for _, p := range strings.Split(s, ",") {
			if _, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err != nil {
				return fmt.Errorf("%q is not a list of integers", s)
			}
		}
	case "truncatemap":
		if _, _, _, err := parseTruncateTable(s); err != nil {
			return err
		}
	case "gobackmethod":
		if s != "swap" && s != "copy" && s != "copy-open" && s != "copyOpen" {
			return fmt.Errorf("%q is not swap, copy or copy-open", s)
		}
	}
	f.set = true
	if f.kind == "list" || f.kind == "intlist" || f.kind == "truncatemap" {
		f.raw = append(f.raw, s)
	} else {
		f.raw = []string{s}
	}
	return nil
}

// value converts the flag to its JSON value.
func (f *fval) value(stdin io.Reader) (any, error) {
	s := strings.Join(f.raw, ",")
	switch f.kind {
	case "int":
		n, _ := strconv.ParseInt(s, 10, 64)
		return n, nil
	case "float":
		n, _ := strconv.ParseFloat(s, 64)
		return n, nil
	case "bool", "negbool", "booltext":
		b, _ := strconv.ParseBool(s)
		return b, nil
	case "list":
		out := []string{}
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out, nil
	case "intlist":
		out := []int64{}
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				n, _ := strconv.ParseInt(p, 10, 64)
				out = append(out, n)
			}
		}
		return out, nil
	case "truncatemap":
		out := []map[string]any{}
		for _, p := range f.raw {
			sch, tbl, mode, _ := parseTruncateTable(p)
			out = append(out, map[string]any{"schema": sch, "table": tbl, "onTruncate": mode})
		}
		return out, nil
	case "nstring":
		if s == "none" {
			return nil, nil
		}
		return s, nil
	case "gobackmethod":
		if s == "copy-open" {
			return "copyOpen", nil
		}
		return s, nil
	case "text":
		raw, err := readAtFile(s, stdin)
		if err != nil {
			return nil, err
		}
		return strings.TrimSpace(string(raw)), nil
	case "duration":
		n, _ := parseSeconds(s)
		return n, nil
	case "file":
		raw, err := readTextFile(s, stdin)
		if err != nil {
			return nil, err
		}
		return string(raw), nil
	case "jsonfile":
		raw, err := readTextFile(s, stdin)
		if err != nil {
			return nil, err
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			// never the decoder's message: it can name a character of a file that holds a secret
			return nil, usagef("the file is not valid JSON")
		}
		return v, nil
	case "json":
		raw, err := readAtFile(s, stdin)
		if err != nil {
			return nil, err
		}
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, usagef("not valid JSON: %v", err)
		}
		return v, nil
	}
	return s, nil
}

// parseTruncateTable reads SCHEMA.TABLE=inherit|block|apply (the per-table truncate setting of a mirror).
func parseTruncateTable(s string) (schema, table, mode string, err error) {
	name, mode, ok := strings.Cut(s, "=")
	schema, table, ok2 := strings.Cut(name, ".")
	if !ok || !ok2 || schema == "" || table == "" || (mode != "inherit" && mode != "block" && mode != "apply") {
		return "", "", "", fmt.Errorf("%q is not SCHEMA.TABLE=inherit|block|apply", s)
	}
	return schema, table, mode, nil
}

// queryString is the flag as a query value.
func (f *fval) queryString() string {
	if f.kind == "list" || f.kind == "intlist" {
		return strings.Join(f.raw, ",")
	}
	if f.kind == "booltext" {
		b, _ := strconv.ParseBool(strings.Join(f.raw, ""))
		return strconv.FormatBool(b)
	}
	return strings.Join(f.raw, "")
}

// readAtFile returns the text, or the content of the file when it starts with @
// ("@-" is the standard input of the process).
func readAtFile(s string, stdin io.Reader) ([]byte, error) {
	if !strings.HasPrefix(s, "@") {
		return []byte(s), nil
	}
	if s == "@-" {
		return io.ReadAll(io.LimitReader(stdin, 16<<20))
	}
	b, err := os.ReadFile(s[1:])
	if err != nil {
		return nil, exitf(ExitFailure, "%v", err)
	}
	return b, nil
}

// parseSeconds reads a duration ("90m", "24h") as whole seconds; a bare number is seconds.
func parseSeconds(s string) (int64, error) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration such as 24h", s)
	}
	return int64(d / time.Second), nil
}

// readTextFile returns the content of the file at path, or the standard input for "-". The text is at most 64 KiB (a statement or an endorsement).
func readTextFile(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		b, err := io.ReadAll(io.LimitReader(stdin, 64<<10+1))
		if err == nil && len(b) > 64<<10 {
			return nil, usagef("the standard input is larger than 64 KiB: a statement or an endorsement is not that long, so it was not cut and sent")
		}
		return b, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, exitf(ExitFailure, "%v", err)
	}
	if len(b) > 64<<10 {
		return nil, usagef("%s is larger than 64 KiB", path)
	}
	return b, nil
}

// setPath sets a dotted member of a JSON object, making the objects on the way.
func setPath(m map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[parts[len(parts)-1]] = v
}

// getPath reads the member that setPath writes; ok is false when the path is not there (or the flag has no member of the body).
func getPath(m map[string]any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	parts := strings.Split(path, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			return nil, false
		}
		m = next
	}
	v, ok := m[parts[len(parts)-1]]
	return v, ok
}

// requireTrueAcknowledgement refuses a required acknowledge-* flag that says false, from the flag or from --data: the acknowledgement is what the server asks for, and a request
// that carries false would only be sent to be refused.
func requireTrueAcknowledgement(command string, f FlagSpec, v any) error {
	if f.Kind != "bool" || !strings.HasPrefix(f.Name, "acknowledge-") {
		return nil
	}
	if b, _ := v.(bool); !b {
		return usagef("%s: --%s must be true: it is the acknowledgement that the command needs (false is not an answer; leave the command out instead)", command, f.Name)
	}
	return nil
}

func firstArg(args []string) string {
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

// request builds the request of a spec from the arguments and the flags.
func (s Spec) request(args []string, vals map[string]*fval, data string, stdin io.Reader) (Request, error) {
	req := Request{Path: map[string]string{}, Query: url.Values{}}
	min, max := 0, len(s.Args)
	for _, a := range s.Args {
		if !a.Optional {
			min++
		}
	}
	if len(args) < min || len(args) > max {
		var names []string
		for _, a := range s.Args {
			names = append(names, a.Name)
		}
		return req, usagef("%s takes %s (got %d argument(s))", s.Name, argCount(names, min), len(args))
	}
	body := map[string]any{}
	if data != "" {
		raw, err := readAtFile(data, stdin)
		if err != nil {
			return req, err
		}
		if err := json.Unmarshal(raw, &body); err != nil || body == nil {
			// null decodes into a nil map, which the flags could not be written into
			return req, usagef("--data is not a JSON object")
		}
	}
	for i, a := range s.Args {
		if i >= len(args) {
			break
		}
		v := args[i]
		if a.AlsoBody != "" {
			setPath(body, a.AlsoBody, v)
		}
		if a.AlsoQuery != "" {
			req.Query.Set(a.AlsoQuery, v)
		}
		if a.AlsoBody != "" && a.Kind != ArgTable {
			setPath(body, a.AlsoBody, v)
		}
		switch {
		case a.Kind == ArgDatabase:
			req.Path["databaseName"] = v
		case a.Kind == ArgSchema:
			db, sch, ok := strings.Cut(v, "/")
			if !ok || db == "" || sch == "" {
				return req, usagef("%q is not database/schema", v)
			}
			req.Path["databaseName"], req.Path["schemaName"] = db, sch
		case a.Kind == ArgTable:
			db, rest, ok := strings.Cut(v, "/")
			sch, tbl, ok2 := strings.Cut(rest, ".")
			if !ok || !ok2 || db == "" || sch == "" || tbl == "" {
				return req, usagef("%q is not database/schema.table", v)
			}
			req.Path["databaseName"], req.Path["schemaName"], req.Path["tableName"] = db, sch, tbl
			if a.AlsoBody != "" {
				// the typed confirmation of a table is schema.table
				setPath(body, a.AlsoBody, sch+"."+tbl)
			}
		case a.Path != "":
			req.Path[a.Path] = v
		case a.Body != "":
			setPath(body, a.Body, v)
		case a.Query != "":
			req.Query.Set(a.Query, v)
		}
	}
	for _, f := range s.Flags {
		v := vals[f.Name]
		if v == nil || !v.set {
			if f.Required {
				// --data may carry it: what counts is the body that is merged
				given, ok := getPath(body, f.Body)
				if !ok {
					return req, usagef("%s: --%s is required", s.Name, f.Name)
				}
				if err := requireTrueAcknowledgement(s.Name, f, given); err != nil {
					return req, err
				}
			}
			continue
		}
		switch {
		case f.Query != "":
			req.Query.Set(f.Query, v.queryString())
		case f.Body != "":
			jv, err := v.value(stdin)
			if err != nil {
				return req, err
			}
			if f.Required {
				if err := requireTrueAcknowledgement(s.Name, f, jv); err != nil {
					return req, err
				}
			}
			setPath(body, f.Body, jv)
		}
	}
	for k, v := range s.Fixed {
		setPath(body, k, v)
	}
	if s.NeedBody && len(body) == 0 {
		return req, usagef("%s: give at least one flag, or the members to change with --data", s.Name)
	}
	if len(body) > 0 || s.SendBody {
		req.Body = body
	}
	if len(req.Query) == 0 {
		req.Query = nil
	}
	return req, nil
}

func argCount(names []string, min int) string {
	if len(names) == 0 {
		return "no arguments"
	}
	if min == len(names) {
		return strings.Join(names, " ")
	}
	return strings.Join(names, " ") + " (some optional)"
}
