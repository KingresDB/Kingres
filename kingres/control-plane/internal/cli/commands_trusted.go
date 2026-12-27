// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// The commands of the list of trusted table owners (issue 57, ADR 0068): `settings trusted-owners list|add|remove`. The list is the cluster setting
// analytics.trustedOwners; it is changed with updateClusterSettings (add and remove members) and read with getClusterSettings.

const trustedOwnersWhat = "A listed role is, for its tables, as good as the rights of the service role (a superuser): the code of its owner runs in the session of the service role\n" +
	"while a table is converted between heap and columnar or a time-partitioning policy runs. List only a role that you would give superuser access to.\n" +
	"A listed role is trusted together with everyone who can become it. The match is by the identity of the role on each server group: a role that was dropped\n" +
	"and made again under the same name is not trusted. The list is empty by default; every change is audited."

func trustedOwnersCommands() []*Command {
	return []*Command{trustedOwnersList(), trustedOwnersChange("add"), trustedOwnersChange("remove")}
}

func trustedOwnersList() *Command {
	return &Command{
		Name:  "settings trusted-owners list",
		Short: "the roles whose tables the analytics operations may touch, with what is true of each",
		Usage: "[flags]",
		Ops:   []string{"getClusterSettings"},
		Long:  trustedOwnersWhat,
		Run: func(c *Ctx, args []string) error {
			if len(args) != 0 {
				return usagef("settings trusted-owners list takes no arguments")
			}
			resp, err := c.Call("getClusterSettings", Request{})
			if err != nil {
				return c.problem(err)
			}
			if c.G.JSON {
				writeJSON(c.Out(), resp.Body)
				return nil
			}
			v, err := decode(resp.Body)
			if err != nil {
				return err
			}
			renderTrustedOwners(c.Out(), v)
			return nil
		},
	}
}

func renderTrustedOwners(w io.Writer, v any) {
	a, _ := lookup(v, "analytics").(map[string]any)
	info, _ := a["trustedOwnersInfo"].([]any)
	if len(info) == 0 {
		fmt.Fprintln(w, "no trusted owners (the list is empty: only superusers own tables that the analytics operations may touch)")
	} else {
		renderList(w, info, []Col{{Head: "role", Path: "name"}, {Head: "exists", Path: "exists"}, {Head: "can log in", Path: "canLogin"}, {Head: "identity", Path: "identity"}, {Head: "members", Path: "members"}})
	}
	if ws, _ := a["trustedOwnersWarnings"].([]any); len(ws) > 0 {
		fmt.Fprintln(w, "\nwarnings:")
		for _, x := range ws {
			fmt.Fprintf(w, "  %v\n", x)
		}
	}
	if on, _ := a["allowNonSuperuserOwners"].(bool); on {
		fmt.Fprintln(w, "\nthe deprecated global switch analytics.allowNonSuperuserOwners is on: every owner is trusted and the list has no effect")
	}
}

// trustedOwnersChange is `add` or `remove`.
func trustedOwnersChange(verb string) *Command {
	var allowGroup bool
	var confirm, confirmDiff string
	name := "settings trusted-owners " + verb
	short := "add roles to the list of trusted table owners (asks you to type each role name; --yes is not accepted)"
	if verb == "remove" {
		short = "remove roles from the list of trusted table owners (a role that is not listed is accepted)"
	}
	cmd := &Command{
		Name:  name,
		Short: short,
		Usage: "ROLE... [flags]",
		Ops:   []string{"updateClusterSettings"},
		Long:  trustedOwnersWhat,
	}
	cmd.Flags = func(fs *flag.FlagSet) {
		allowGroup, confirm, confirmDiff = false, "", ""
		if verb == "add" {
			fs.BoolVar(&allowGroup, "allow-group-role", false, "confirm that a role that cannot log in is meant (trusting a group trusts every member)")
			fs.StringVar(&confirmDiff, "confirm-differences", "", "role names (comma separated) whose attributes or memberships differ between the server groups and that you checked on each server; without it such an add is refused")
			fs.StringVar(&confirm, "confirm", "", "the role names again, comma separated, instead of typing them (for a script; --yes does not confirm an add)")
		}
	}
	cmd.Run = func(c *Ctx, args []string) error {
		if len(args) == 0 {
			return usagef("%s needs at least one ROLE", name)
		}
		if verb == "add" {
			if err := confirmTyped(c, args, confirm); err != nil {
				return err
			}
		} else if err := c.confirm("remove " + strings.Join(args, ", ") + " from the list of trusted table owners"); err != nil {
			return err
		}
		to := map[string]any{verb: args}
		if allowGroup {
			to["allowGroupRole"] = true
		}
		if confirmDiff != "" {
			var names []string
			for _, n := range strings.Split(confirmDiff, ",") {
				if n = strings.TrimSpace(n); n != "" {
					names = append(names, n)
				}
			}
			to["confirmDifferences"] = names
		}
		resp, err := c.Call("updateClusterSettings", Request{Body: map[string]any{"analytics": map[string]any{"trustedOwners": to}}})
		if err != nil {
			return c.problem(err)
		}
		if c.G.JSON {
			writeJSON(c.Out(), resp.Body)
			return nil
		}
		if resp.Status == 202 {
			return c.showTask(resp)
		}
		v, _ := decode(resp.Body)
		renderTrustedOwners(c.Out(), v)
		return nil
	}
	return cmd
}

// confirmTyped asks for every role name to be typed, since the add is a decision about each role. --yes does not stand in for it. A script gives the same names with
// --confirm.
func confirmTyped(c *Ctx, roles []string, given string) error {
	if given != "" {
		got := map[string]bool{}
		for _, g := range strings.Split(given, ",") {
			got[strings.TrimSpace(g)] = true
		}
		for _, r := range roles {
			if !got[r] {
				return usagef("--confirm must name every role that is added; %q is missing", r)
			}
		}
		return nil
	}
	if !c.App.terminal() {
		return usagef("adding a trusted owner needs the role name typed to confirm: run it in a terminal, or repeat the names with --confirm (--yes is not accepted)")
	}
	fmt.Fprintln(c.App.Stderr, trustedOwnersWhat)
	for _, r := range roles {
		fmt.Fprintf(c.App.Stderr, "\nType the role name %s to trust its tables: ", r)
		line, err := c.readLine()
		if err != nil {
			return exitf(ExitCanceled, "interrupted")
		}
		if strings.TrimSpace(line) != r {
			return exitf(ExitCanceled, "not confirmed")
		}
	}
	return nil
}

// renderClusterSettings is the detail view of `cluster settings`: the members as they are, the trusted owners and the deprecated switch in words.
func renderClusterSettings(w io.Writer, m map[string]any) {
	rest := map[string]any{}
	for k, v := range m {
		if k != "analytics" && k != "warnings" {
			rest[k] = v
		}
	}
	renderDetail(w, rest, nil)
	defer printSentences(w, "warnings", m["warnings"])
	a, ok := m["analytics"].(map[string]any)
	if !ok {
		return
	}
	sw := "off"
	if on, _ := a["allowNonSuperuserOwners"].(bool); on {
		sw = "on (deprecated: trusts every role, the list has no effect)"
	}
	fmt.Fprintf(w, "analytics.allowNonSuperuserOwners  %s\n", sw)
	owners, _ := a["trustedOwners"].([]any)
	list := "none"
	if len(owners) > 0 {
		var n []string
		for _, o := range owners {
			n = append(n, fmt.Sprint(o))
		}
		list = strings.Join(n, ", ")
	}
	fmt.Fprintf(w, "analytics.trustedOwners            %s\n", list)
}
