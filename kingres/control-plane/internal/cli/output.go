// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var taskCols = []Col{
	{Head: "id", Path: "id"},
	{Head: "kind", Path: "kind"},
	{Head: "state", Path: "state"},
	{Head: "progress", Path: "progress.percent", Fmt: "pct"},
	{Head: "step", Path: "progress.currentStep"},
	{Head: "subject", Path: "subject.id"},
	{Head: "created by", Path: "createdBy"},
	{Head: "created", Path: "createdAt"},
	{Head: "updated", Path: "updatedAt"},
	{Head: "detail", Path: "detail"},
	{Head: "error code", Path: "error.code"},
	{Head: "error", Path: "error.message"},
}

var taskListCols = []Col{
	{Head: "id", Path: "id"},
	{Head: "kind", Path: "kind"},
	{Head: "state", Path: "state"},
	{Head: "progress", Path: "progress.percent", Fmt: "pct"},
	{Head: "subject", Path: "subject.id"},
	{Head: "by", Path: "createdBy"},
	{Head: "updated", Path: "updatedAt"},
}

// problem prepares an error of a call for the exit: in JSON mode the problem
// document itself is the message, without a prefix, so that a script can
// parse it from the standard error.
func (c *Ctx) problem(err error) error {
	var ae *APIError
	if c.G.JSON && errors.As(err, &ae) && len(ae.Raw) > 0 {
		return &ExitError{Code: ae.ExitCode(), Err: errors.New(strings.TrimSpace(string(ae.Raw))), Plain: true}
	}
	return err
}

// show prints the answer of a successful call.
func (c *Ctx) show(s Spec, resp *Response) error {
	if resp.Status == 202 {
		return c.showTask(resp)
	}
	if len(strings.TrimSpace(string(resp.Body))) == 0 {
		if !c.G.JSON {
			fmt.Fprintln(c.Out(), firstNonEmpty(s.Done, "done"))
		}
		return nil
	}
	if c.G.JSON {
		writeJSON(c.Out(), resp.Body)
		return c.verdict(s, resp.Body)
	}
	v, err := decode(resp.Body)
	if err != nil { // not JSON: show it as it is
		c.Out().Write(resp.Body) //nolint:errcheck
		return nil               //nolint:nilerr
	}
	renderValue(c, s, v)
	return c.verdict(s, resp.Body)
}

// verdict asks the Verdict of a command with the answer, after it was shown.
func (c *Ctx) verdict(s Spec, body []byte) error {
	if s.Verdict == nil {
		return nil
	}
	v, err := decode(body)
	if err != nil {
		return nil //nolint:nilerr // not an object: nothing to judge
	}
	if m, ok := v.(map[string]any); ok {
		return s.Verdict(m)
	}
	return nil
}

func renderValue(c *Ctx, s Spec, v any) {
	key := firstNonEmpty(s.Items, "items")
	if m, ok := v.(map[string]any); ok {
		if items, ok := m[key].([]any); ok {
			renderList(c.Out(), items, s.Cols)
			if nc, ok := m["nextCursor"].(string); ok && nc != "" {
				fmt.Fprintf(c.Out(), "\nmore: --cursor %s\n", nc)
			}
			return
		}
		if s.Detail != nil {
			s.Detail(c.Out(), m)
			return
		}
		renderDetail(c.Out(), m, s.Cols)
		return
	}
	if l, ok := v.([]any); ok {
		renderList(c.Out(), l, s.Cols)
		return
	}
	fmt.Fprintln(c.Out(), cell(v, ""))
}

// followPages reads every page after the first and joins the elements.
func (c *Ctx) followPages(s Spec, req Request, first *Response) (*Response, error) {
	v, err := decode(first.Body)
	if err != nil {
		return first, nil //nolint:nilerr // not a page: the answer stands as it is
	}
	result, ok := v.(map[string]any)
	if !ok {
		return first, nil
	}
	key := firstNonEmpty(s.Items, "items")
	items, _ := result[key].([]any)
	page := result
	seen := map[string]bool{}
	for {
		nc, _ := page["nextCursor"].(string)
		if nc == "" {
			break
		}
		// A server that repeats a cursor, or never ends, does not make the command loop for ever.
		if seen[nc] || len(seen) >= 10000 {
			return nil, exitf(ExitFailure, "the server's pages do not end (cursor %q came again); use --limit and --cursor to read them by hand", nc)
		}
		seen[nc] = true
		q := url.Values{}
		for k, vv := range req.Query {
			q[k] = vv
		}
		q.Set("cursor", nc)
		r2 := req
		r2.Query = q
		resp, err := c.Call(s.Op, r2)
		if err != nil {
			return nil, err
		}
		v, err := decode(resp.Body)
		pm, isObj := v.(map[string]any)
		if err != nil || !isObj {
			return nil, exitf(ExitFailure, "a page of the list is not a JSON object")
		}
		page = pm
		more, _ := page[key].([]any)
		items = append(items, more...)
	}
	result["nextCursor"] = nil
	result[key] = items
	b, err := marshalJSON(result)
	if err != nil {
		return nil, err
	}
	return &Response{Status: first.Status, Header: first.Header, Body: b}, nil
}

// showTask prints the task of a 202 answer and, with --wait, follows it.
func (c *Ctx) showTask(resp *Response) error {
	v, err := decode(resp.Body)
	m, _ := v.(map[string]any)
	if err != nil || m == nil {
		return exitf(ExitFailure, "the server accepted the request but sent no task")
	}
	id := cell(m["id"], "")
	if !c.G.Wait {
		if c.G.JSON {
			writeJSON(c.Out(), resp.Body)
			return nil
		}
		fmt.Fprintf(c.Out(), "task %s (%s) %s\n", id, cell(m["kind"], ""), cell(m["state"], ""))
		fmt.Fprintf(c.Out(), "follow it with: kingres-cli task wait %s\n", id)
		return nil
	}
	return c.waitAndShow(id)
}

// waitAndShow follows a task to its end and prints it; a failed or paused task
// and a timeout are errors of their own exit codes.
func (c *Ctx) waitAndShow(id string) error {
	body, state, werr := c.waitTask(id)
	if body != nil {
		if c.G.JSON {
			writeJSON(c.Out(), body)
		} else if v, err := decode(body); err == nil {
			if m, ok := v.(map[string]any); ok {
				renderDetail(c.Out(), m, taskCols)
			}
		}
	}
	if werr != nil {
		return werr
	}
	switch state {
	case "done":
		return nil
	case "failed":
		return exitf(ExitTaskFailed, "task %s failed", id)
	default:
		return exitf(ExitTaskFailed, "task %s is %s: it waits for an operator (see its detail); repeat the command or cancel the task", id, state)
	}
}

// waitTask polls GET /tasks/{id} until the task is done, failed or paused. It
// returns the last body it read. It writes a line to the standard error when
// the state, the percentage or the step changes.
func (c *Ctx) waitTask(id string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(c.Ctx, c.G.WaitTimeout)
	defer cancel()
	interval := c.App.PollInterval
	if interval <= 0 {
		interval = time.Second
	}
	cl, err := c.Client()
	if err != nil {
		return nil, "", err
	}
	var last []byte
	prev, prevWhy := "", ""
	for {
		resp, err := cl.Call(ctx, "getTask", Request{Path: map[string]string{"taskId": id}})
		if err != nil {
			if ctx.Err() != nil && c.Ctx.Err() == nil {
				return last, "", exitf(ExitTimeout, "task %s was still running after %s; it goes on, follow it with 'kingres-cli task wait %s'", id, c.G.WaitTimeout, id)
			}
			var ee *ExitError
			if errors.As(err, &ee) && ee.Code == ExitCanceled {
				return last, "", exitf(ExitCanceled, "interrupted; task %s goes on (kingres-cli task wait %s)", id, id)
			}
			if why := transientTaskRead(err, last != nil); why != "" {
				// The task goes on on the server: an instance restart (the one that hosts the system database among them) makes
				// the task endpoint answer 503 for a few seconds. Keep following until the --wait-timeout.
				if why != prevWhy {
					c.Infof("task %s: the server cannot answer now (%s); still following it", id, why)
					prevWhy = why
				}
				if err := c.sleep(ctx, interval); err != nil {
					if c.Ctx.Err() != nil {
						return last, "", exitf(ExitCanceled, "interrupted; task %s goes on (kingres-cli task wait %s)", id, id)
					}
					return last, "", exitf(ExitTimeout, "task %s was still running after %s; it goes on, follow it with 'kingres-cli task wait %s'", id, c.G.WaitTimeout, id)
				}
				if interval < 5*time.Second {
					interval += interval / 2
				}
				continue
			}
			return last, "", c.problem(err)
		}
		last = resp.Body
		prevWhy = ""
		v, _ := decode(resp.Body)
		m, _ := v.(map[string]any)
		state := cell(lookup(m, "state"), "")
		line := fmt.Sprintf("task %s %s %s %s", id, state, cell(lookup(m, "progress.percent"), "pct"), cell(lookup(m, "progress.currentStep"), ""))
		if line != prev {
			c.Infof("%s", strings.TrimSpace(line))
			prev = line
		}
		switch state {
		case "done", "failed", "paused":
			return last, state, nil
		}
		if err := c.sleep(ctx, interval); err != nil {
			if c.Ctx.Err() != nil {
				return last, "", exitf(ExitCanceled, "interrupted; task %s goes on (kingres-cli task wait %s)", id, id)
			}
			return last, "", exitf(ExitTimeout, "task %s was still running after %s; it goes on, follow it with 'kingres-cli task wait %s'", id, c.G.WaitTimeout, id)
		}
		if interval < 5*time.Second {
			interval += interval / 2
		}
	}
}

func (c *Ctx) sleep(ctx context.Context, d time.Duration) error {
	if c.App.Sleep != nil {
		return c.App.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// extraLines renders the members of a problem that go beyond the standard ones.
func (e *APIError) extraLines() string {
	var sb strings.Builder
	for _, k := range sortedKeys(e.Extra) {
		v, err := decode(e.Extra[k])
		if err != nil {
			continue
		}
		switch x := v.(type) {
		case []any:
			for _, it := range x {
				if m, ok := it.(map[string]any); ok && (k == "blockers" || k == "reasons") {
					fmt.Fprintf(&sb, "\n  %s: %s", k, strings.TrimSpace(cell(m["code"], "")+" "+cell(firstOf(m, "object", "table"), "")+": "+cell(m["message"], "")))
					continue
				}
				fmt.Fprintf(&sb, "\n  %s: %s", k, cell(it, ""))
			}
		default:
			fmt.Fprintf(&sb, "\n  %s: %s", k, cell(v, ""))
		}
	}
	return sb.String()
}

func firstOf(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

var _ = strconv.Itoa

// transientTaskRead tells whether a failed read of GET /tasks/{id} is a state the server leaves by itself, with the text for the note on the
// standard error ("" when it is not). The 503 codes of "cannot serve now" (README, Errors) are: system_database_stopped while the instance that
// hosts the system database stops or restarts (an instance restart task ends in that window), and the leader, map group and quorum codes during
// a failover. A refused or lost connection is one only after the task was read once (the server itself may restart); before that it is a wrong
// address and is reported at once.
func transientTaskRead(err error, seenTask bool) string {
	var ae *APIError
	if errors.As(err, &ae) {
		if ae.Status != 503 {
			return ""
		}
		switch ae.Code {
		case "system_database_stopped", "leader_unavailable", "map_group_unavailable", "quorum_unavailable", "service_unavailable":
			return "503 " + ae.Code
		}
		return ""
	}
	var ee *ExitError
	if seenTask && errors.As(err, &ee) && ee.Code == ExitConnect {
		return "connection: " + ee.Error()
	}
	return ""
}
