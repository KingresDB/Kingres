// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"fmt"
	"net/url"
	"strings"
)

// goBackExplain is what "database snapshot go-back" says before it asks (design 13.5): the text of the method that was chosen, what it costs and when it takes effect, and
// what is lost. It asks the server for the plan, which is the same text the console shows; a plan that cannot be had stops the command with the server's own answer.
func goBackExplain(c *Ctx, args []string, req Request) (string, error) {
	if len(args) < 2 {
		return "", nil
	}
	body, _ := req.Body.(map[string]any)
	method, _ := body["method"].(string)
	resp, err := c.Call("getDatabaseSnapshotGoBackPlan", Request{Path: map[string]string{"databaseName": args[0], "snapshotId": args[1]}})
	if err != nil {
		return "", c.problem(err)
	}
	var plan struct {
		Methods []struct {
			Method string `json:"method"`
			Text   string `json:"text"`
		} `json:"methods"`
		Lost []string `json:"lost"`
	}
	if err := resp.JSON(&plan); err != nil {
		return "", nil
	}
	var b strings.Builder
	for _, m := range plan.Methods {
		if m.Method == method && m.Text != "" {
			fmt.Fprintf(&b, "Method %s: %s\n", method, sanitize(m.Text))
		}
	}
	if len(plan.Lost) > 0 {
		b.WriteString("What is lost:\n")
		for _, l := range plan.Lost {
			fmt.Fprintf(&b, "  - %s\n", sanitize(l))
		}
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// tableGoBackExplain is what "table snapshot go-back" says before it asks (design 15.3): what is lost, the lock, the refusals and the warnings of the plan of the table, which
// is the same text the console shows.
func tableGoBackExplain(c *Ctx, args []string, req Request) (string, error) {
	if len(args) < 2 {
		return "", nil
	}
	db, rest, ok := strings.Cut(args[0], "/")
	sch, tbl, ok2 := strings.Cut(rest, ".")
	if !ok || !ok2 {
		return "", nil
	}
	q := url.Values{}
	if body, _ := req.Body.(map[string]any); body != nil {
		if keep, ok := body["keepBefore"].(bool); ok && !keep {
			q.Set("keepBefore", "false")
		}
	}
	if len(q) == 0 {
		q = nil
	}
	resp, err := c.Call("getTableSnapshotGoBackPlan", Request{Path: map[string]string{"databaseName": db, "schemaName": sch, "tableName": tbl, "snapshotId": args[1]}, Query: q})
	if err != nil {
		return "", c.problem(err)
	}
	var plan struct {
		Lost     []string `json:"lost"`
		Warnings []string `json:"warnings"`
		Refusals []struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		} `json:"refusals"`
	}
	if err := resp.JSON(&plan); err != nil {
		return "", nil
	}
	var b strings.Builder
	if len(plan.Refusals) > 0 {
		b.WriteString("The plan refuses:\n")
		for _, r := range plan.Refusals {
			fmt.Fprintf(&b, "  - %s: %s\n", sanitize(r.Code), sanitize(r.Detail))
		}
	}
	if len(plan.Lost) > 0 {
		b.WriteString("What is lost:\n")
		for _, l := range plan.Lost {
			fmt.Fprintf(&b, "  - %s\n", sanitize(l))
		}
	}
	for _, w := range plan.Warnings {
		fmt.Fprintf(&b, "Note: %s\n", sanitize(w))
	}
	return strings.TrimRight(b.String(), "\n"), nil
}
