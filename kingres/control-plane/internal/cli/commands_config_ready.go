// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// configReadyCommand is "config ready": the readiness result of one configuration change (issue 117, ADR 0088). Without --wait it asks once; with --wait it
// asks again until the result is ready, cannot become ready by waiting (blocked, superseded) or the --wait-timeout runs out.
func configReadyCommand() *Command {
	var change, revision, taskID int64
	var servers, database string
	return &Command{
		Name:  "config ready",
		Short: "whether a configuration change is effective on every server it concerns (use --wait to wait for it)",
		Usage: "(--change ID | --revision N | --task ID) [--servers a,b] [--database DB]",
		Ops:   []string{"getConfigReadiness"},
		Long: "Reads every server now and answers ready, notReady, blocked, unknown or superseded. ready: every server answered, holds the change and runs the value on every instance. " +
			"notReady: a server is expected to catch up. blocked: a server needs an action (a failed apply, a narrower value that wins, a restart). unknown: a server did not answer or lacks the data. " +
			"superseded: a later change touched the same value (ask for that one).\n" +
			"The result covers connections made now. Sessions that are open already follow a reload only for some parameters; the answer says which (sessionEffect) and whether clients must make new connections.\n" +
			"--servers narrows the check to the servers that receive traffic. --database adds the check of a database level value that would override the change there.\n" +
			"Exit codes: 0 ready; 11 with --wait: the --wait-timeout ran out; 11 without --wait: asked once and the result is notReady or unknown (the result is in the output); 13 blocked or superseded, which waiting does not fix. With --wait a read that fails for a reason the server leaves by itself is asked again.",
		Flags: func(fs *flag.FlagSet) {
			change, revision, taskID, servers, database = 0, 0, 0, "", ""
			fs.Int64Var(&change, "change", 0, "the change id of a row of 'config changes' (the whole change of that revision is checked)")
			fs.Int64Var(&revision, "revision", 0, "the revision of the change")
			fs.Int64Var(&taskID, "task", 0, "the config.apply task the apply or revert command printed")
			fs.StringVar(&servers, "servers", "", "only these servers, comma separated")
			fs.StringVar(&database, "database", "", "a database whose sessions matter")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 0 {
				return usagef("config ready takes no arguments")
			}
			n := 0
			q := url.Values{}
			for _, kv := range []struct {
				name string
				v    int64
			}{{"changeId", change}, {"revision", revision}, {"taskId", taskID}} {
				if kv.v != 0 {
					n++
					q.Set(kv.name, strconv.FormatInt(kv.v, 10))
				}
			}
			if n != 1 {
				return usagef("config ready needs exactly one of --change, --revision and --task")
			}
			if servers != "" {
				q.Set("serverIds", servers)
			}
			if database != "" {
				q.Set("database", database)
			}
			ctx := c.Ctx
			if c.G.Wait {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(c.Ctx, c.G.WaitTimeout)
				defer cancel()
			}
			interval := c.App.PollInterval
			if interval <= 0 {
				interval = 2 * time.Second
			}
			var last string
			for {
				resp, err := c.Call("getConfigReadiness", Request{Query: q})
				if err != nil {
					if c.G.Wait && ctx.Err() != nil && c.Ctx.Err() == nil {
						return exitf(ExitTimeout, "the change was still not ready after %s", c.G.WaitTimeout)
					}
					// With --wait a read that fails for a reason the server leaves by itself (a 503 during a leader change, a lost connection after an
					// answer) is asked again until the timeout, which is when a user most wants to wait.
					if note := transientTaskRead(err, last != ""); c.G.Wait && note != "" {
						c.Infof("the read failed (%s); asking again", note)
						if serr := c.sleep(ctx, interval); serr != nil {
							if c.Ctx.Err() != nil {
								return exitf(ExitCanceled, "interrupted")
							}
							return exitf(ExitTimeout, "the change was still not ready after %s (the last read failed: %s)", c.G.WaitTimeout, note)
						}
						continue
					}
					return c.problem(err)
				}
				v, derr := decode(resp.Body)
				m, _ := v.(map[string]any)
				if derr != nil || m == nil {
					return exitf(ExitFailure, "the readiness answer is not a JSON object")
				}
				result := cell(m["result"], "")
				final := !c.G.Wait || result == "ready" || result == "blocked" || result == "superseded"
				if final {
					if c.G.JSON {
						writeJSON(c.Out(), resp.Body)
					} else {
						renderReadiness(c.Out(), m)
					}
				} else if result != last {
					c.Infof("%s: %s", result, outstandingText(m))
				}
				last = result
				if final {
					return readyExit(result, m)
				}
				if err := c.sleep(ctx, interval); err != nil {
					if c.Ctx.Err() != nil {
						return exitf(ExitCanceled, "interrupted")
					}
					// The time ran out: show the last answer and say which servers are outstanding.
					if c.G.JSON {
						writeJSON(c.Out(), resp.Body)
					} else {
						renderReadiness(c.Out(), m)
					}
					return exitf(ExitTimeout, "the change was still %s after %s: %s", result, c.G.WaitTimeout, outstandingText(m))
				}
			}
		},
	}
}

func readyExit(result string, m map[string]any) error {
	switch result {
	case "ready":
		return nil
	case "blocked", "superseded":
		return exitf(ExitNotReady, "the change is %s: %s", result, outstandingText(m))
	}
	return exitf(ExitTimeout, "the change is %s: %s", result, outstandingText(m))
}

// outstandingText lists the servers that are not effective.
func outstandingText(m map[string]any) string {
	var parts []string
	if os, ok := m["outstanding"].([]any); ok {
		for _, it := range os {
			o, _ := it.(map[string]any)
			parts = append(parts, cell(o["serverId"], "")+" "+cell(o["state"], ""))
		}
	}
	if d, _ := m["detail"].(string); d != "" {
		parts = append(parts, d)
	}
	if ch, ok := m["changes"].([]any); ok {
		for _, it := range ch {
			c, _ := it.(map[string]any)
			if c["supersededBy"] != nil {
				parts = append(parts, "change "+cell(c["changeId"], "")+" is superseded by change "+cell(c["supersededBy"], ""))
			}
		}
	}
	if len(parts) == 0 {
		return "nothing outstanding"
	}
	return strings.Join(parts, ", ")
}

// renderReadiness prints the result: the verdict, the rows of the change, the servers, and what the result covers.
func renderReadiness(w io.Writer, m map[string]any) {
	fmt.Fprintf(w, "result  %s\n", cell(m["result"], ""))
	fmt.Fprintf(w, "based on revision  %s, read at %s\n", cell(m["basedOnRevision"], ""), cell(m["observedAt"], ""))
	if d, _ := m["detail"].(string); d != "" {
		fmt.Fprintf(w, "note  %s\n", d)
	}
	var rows [][]string
	if ch, ok := m["changes"].([]any); ok {
		for _, it := range ch {
			c, _ := it.(map[string]any)
			rows = append(rows, []string{cell(c["changeId"], ""), scopeText(c), cell(c["name"], ""), cell(c["requestedValue"], "(removed)"), cell(c["result"], ""), cell(c["sessionEffect"], "")})
		}
	}
	if len(rows) > 0 {
		fmt.Fprintln(w, "change:")
		printTable(w, []string{"id", "level", "name", "value", "result", "open sessions"}, rows)
	}
	rows = nil
	if ss, ok := m["servers"].([]any); ok {
		for _, it := range ss {
			s, _ := it.(map[string]any)
			state, value, detail := "", "", ""
			if items, ok := s["items"].([]any); ok {
				for _, x := range items {
					i, _ := x.(map[string]any)
					if st := cell(i["state"], ""); state == "" || st != "effective" {
						state = st
						value = cell(i["effectiveValue"], "")
						detail = cell(i["detail"], "")
					}
				}
			}
			for _, x := range anyList(s["instances"]) {
				i, _ := x.(map[string]any)
				if cell(i["state"], "") != "effective" && detail == "" {
					detail = "instance " + cell(i["instanceId"], "") + " " + cell(i["state"], "") + ": " + cell(i["detail"], "")
				}
			}
			rows = append(rows, []string{cell(s["serverId"], ""), cell(s["result"], ""), state, value, cell(s["appliedRevision"], ""), cell(s["observedAt"], "not observed"), detail})
		}
	}
	if len(rows) > 0 {
		fmt.Fprintln(w, "servers:")
		printTable(w, []string{"server", "result", "state", "value", "revision", "observed", "detail"}, rows)
	}
	if cv, ok := m["coverage"].(map[string]any); ok {
		fmt.Fprintf(w, "covers  connections made now; open sessions: %s", cell(cv["existingSessions"], ""))
		if r, _ := cv["sessionRenewalRequired"].(bool); r {
			fmt.Fprint(w, " (long-lived or pooled sessions must be renewed)")
		}
		fmt.Fprintln(w)
		for _, x := range anyList(cv["notAssessed"]) {
			fmt.Fprintf(w, "not assessed  %s\n", cell(x, ""))
		}
	}
}

func anyList(v any) []any {
	l, _ := v.([]any)
	return l
}

func scopeText(c map[string]any) string {
	if s := cell(c["scopeId"], ""); s != "" {
		return cell(c["level"], "") + "@" + s
	}
	return cell(c["level"], "")
}
