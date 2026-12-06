// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

// The command of the OpenAPI document that the server serves (issue 61, contract 0.61.0, a placeholder number). It is code and not a
// Spec because it returns raw bytes (the document is saved as it was received), not a table.

var yamlVersionRe = regexp.MustCompile(`(?m)^info:\s*\n(?:[ \t]+.*\n|\s*\n)*?[ \t]+version:[ \t]*"?([0-9]+\.[0-9]+\.[0-9]+)"?[ \t]*\r?$`)

// documentRevision reads info.version of a document of the given format.
func documentRevision(format string, doc []byte) (string, error) {
	if format == "json" {
		var d struct {
			Info struct {
				Version string `json:"version"`
			} `json:"info"`
		}
		if err := json.Unmarshal(doc, &d); err != nil || d.Info.Version == "" {
			return "", fmt.Errorf("the answer is not an OpenAPI document with info.version")
		}
		return d.Info.Version, nil
	}
	m := yamlVersionRe.FindSubmatch(doc)
	if m == nil {
		return "", fmt.Errorf("the answer is not an OpenAPI document with info.version")
	}
	return string(m[1]), nil
}

func openapiCommand() *Command {
	var format, out string
	var check bool
	return &Command{
		Name:  "openapi",
		Short: "fetch the OpenAPI document of the server (its own contract, YAML or JSON)",
		Usage: "[--format yaml|json] [--out FILE] [--check]",
		Ops:   []string{"getOpenApiYaml", "getOpenApiJson"},
		Long: "The server serves the document of its own build, so it is the contract of that server and not of this program. Any signed-in role may read it. " +
			"The bytes are written to the standard output or to --out as they were received. With --check the revision of the server is compared with the revision " +
			"this program was built against (" + contract.Revision + "): the command ends with an error when they differ, so a script can tell that the program and the server " +
			"speak different contracts; without --out nothing but the verdict is printed.",
		Flags: func(fs *flag.FlagSet) {
			format, out, check = "yaml", "", false
			fs.StringVar(&format, "format", "yaml", "yaml (the document of record) or json")
			fs.StringVar(&out, "out", "", "write the document to this file (replaced when it exists)")
			fs.BoolVar(&check, "check", false, "compare the revision of the server with the revision of this program")
		},
		Run: func(c *Ctx, args []string) error {
			if len(args) != 0 {
				return usagef("openapi takes no argument")
			}
			op := "getOpenApiYaml"
			switch format {
			case "yaml":
			case "json":
				op = "getOpenApiJson"
			default:
				return usagef("--format is yaml or json, not %q", format)
			}
			resp, err := c.Call(op, Request{})
			if err != nil {
				return c.problem(err)
			}
			if out != "" {
				if err := writeFileReplace(out, resp.Body); err != nil {
					return exitf(ExitFailure, "%v", err)
				}
				c.Infof("%s written to %s", op, out)
			} else if !check {
				_, _ = c.Out().Write(resp.Body)
			}
			if !check {
				return nil
			}
			rev, err := documentRevision(format, resp.Body)
			if err != nil {
				return exitf(ExitFailure, "%v", err)
			}
			if rev != contract.Revision {
				return exitf(ExitFailure, "the server serves contract %s and this program was built against contract %s: use the program of the server's version", rev, contract.Revision)
			}
			fmt.Fprintf(c.Out(), "the server and this program speak contract %s\n", rev)
			return nil
		},
	}
}

// writeFileReplace writes the file next to its final name and renames it, so a file with the name is always a whole document.
func writeFileReplace(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.part")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil { //nolint:gosec // the document is public
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}
