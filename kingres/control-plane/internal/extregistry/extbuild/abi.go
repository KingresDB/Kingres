// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"bytes"
	"crypto/sha256"
	"debug/dwarf"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// AbiRoots are the structs whose layout (and the layout of everything they reach) the ABI guard pins: the seven of the design ("Packaging", "ABI agreement") and
// the ones that planner and executor hooks of extensions read most.
var AbiRoots = []string{
	"PlannerInfo", "Query", "Plan", "EState", "TupleTableSlot", "RelationData", "IndexAmRoutine",
	"PlannedStmt", "PlanState", "RelOptInfo", "IndexOptInfo", "ExprContext", "QueryDesc", "FunctionCallInfoBaseData", "HeapTupleData",
}

// abiProbe is compiled with the headers of the installation; the global pointers keep the types in the debug information.
const abiProbe = `#include "postgres.h"
#include "fmgr.h"
#include "access/amapi.h"
#include "access/htup.h"
#include "executor/execdesc.h"
#include "executor/tuptable.h"
#include "nodes/execnodes.h"
#include "nodes/parsenodes.h"
#include "nodes/pathnodes.h"
#include "nodes/plannodes.h"
#include "utils/rel.h"
`

// ABIDigests are the digests of one installation: the profile ("release" or "assert", the layout of some structs differs when assertions are on), the digest
// of every root, and the combined digest.
type ABIDigests struct {
	Profile  string
	Major    int
	Roots    map[string]string
	Closure  string
	Combined string
}

// Text is the form that is pinned in the repository.
func (a ABIDigests) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "profile %s\nmajor %d\n", a.Profile, a.Major)
	names := make([]string, 0, len(a.Roots))
	for k := range a.Roots {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(&b, "%s %s\n", n, a.Roots[n])
	}
	fmt.Fprintf(&b, "closure %s\ncombined %s\n", a.Closure, a.Combined)
	return b.String()
}

func pgConfigValue(pgConfig, flag string) (string, error) {
	out, err := exec.Command(pgConfig, flag).Output() //nolint:gosec // the program the caller names
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", pgConfig, flag, err)
	}
	return strings.TrimSpace(string(out)), nil
}

var versionNumRE = regexp.MustCompile(`^PostgreSQL ([0-9]+)`)

// ComputeABI compiles a probe against the headers of the installation and digests the layout of the roots from the debug information of the object.
func ComputeABI(pgConfig, cc string) (ABIDigests, error) {
	var a ABIDigests
	incl, err := pgConfigValue(pgConfig, "--includedir-server")
	if err != nil {
		return a, err
	}
	ver, err := pgConfigValue(pgConfig, "--version")
	if err != nil {
		return a, err
	}
	m := versionNumRE.FindStringSubmatch(ver)
	if m == nil {
		return a, fmt.Errorf("cannot read the major from %q", ver)
	}
	fmt.Sscanf(m[1], "%d", &a.Major)                            //nolint:errcheck // matched digits
	cfg, err := os.ReadFile(filepath.Join(incl, "pg_config.h")) //nolint:gosec // the header of the installation
	if err != nil {
		return a, err
	}
	a.Profile = "release"
	if regexp.MustCompile(`(?m)^#define USE_ASSERT_CHECKING 1`).Match(cfg) {
		a.Profile = "assert"
	}
	dir, err := os.MkdirTemp("", "extbuild-abi-")
	if err != nil {
		return a, err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a temporary directory
	var src strings.Builder
	src.WriteString(abiProbe)
	for _, r := range AbiRoots {
		fmt.Fprintf(&src, "%s *abi_%s;\n", r, r)
	}
	if err := os.WriteFile(filepath.Join(dir, "probe.c"), []byte(src.String()), 0o600); err != nil {
		return a, err
	}
	obj := filepath.Join(dir, "probe.o")
	// The language standard is fixed: GCC 15 and later default to C23, in which "bool" is a keyword and the debug information names the type
	// differently from C17 ("_Bool"), so the digests of one layout would depend on the default of the compiler (a Fedora builder gave other
	// digests for the same structs).  The layout does not depend on the standard; the names in the digest do.
	cmd := exec.Command(cc, "-std=gnu17", "-g", "-gdwarf-4", "-fno-eliminate-unused-debug-types", "-O0", "-c", "-I", incl, "-o", obj, filepath.Join(dir, "probe.c")) //nolint:gosec // the compiler the caller names
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return a, fmt.Errorf("the probe does not compile against %s: %w\n%s", incl, err, stderr.String())
	}
	f, err := elf.Open(obj)
	if err != nil {
		return a, err
	}
	defer f.Close() //nolint:errcheck // read only
	dw, err := f.DWARF()
	if err != nil {
		return a, fmt.Errorf("no debug information in the probe: %w", err)
	}
	roots, err := rootTypes(dw)
	if err != nil {
		return a, err
	}
	a.Roots = map[string]string{}
	// Every root is digested twice: by itself (the struct and what it embeds by value, pointers by the name of their target), which names the struct that
	// changed, and together with everything that its pointers reach, which is the layout that code sees when it follows them. The closure digest covers all roots.
	closure := &canon{lines: map[string]string{}, follow: true}
	for _, name := range AbiRoots {
		t, ok := roots[name]
		if !ok {
			return a, fmt.Errorf("the probe has no type %s", name)
		}
		c := &canon{lines: map[string]string{}}
		c.ref(t)
		a.Roots[name] = c.digest()
		closure.ref(t)
	}
	a.Closure = closure.digest()
	all := sha256.New()
	for _, name := range AbiRoots {
		fmt.Fprintf(all, "%s %s\n", name, a.Roots[name])
	}
	fmt.Fprintf(all, "closure %s\n", a.Closure)
	a.Combined = hex.EncodeToString(all.Sum(nil))
	return a, nil
}

// rootTypes finds the global variables abi_<Name> and returns the type each points to.
func rootTypes(dw *dwarf.Data) (map[string]dwarf.Type, error) {
	out := map[string]dwarf.Type{}
	r := dw.Reader()
	for {
		e, err := r.Next()
		if err != nil {
			return nil, err
		}
		if e == nil {
			break
		}
		if e.Tag != dwarf.TagVariable {
			continue
		}
		name, _ := e.Val(dwarf.AttrName).(string)
		if !strings.HasPrefix(name, "abi_") {
			continue
		}
		off, ok := e.Val(dwarf.AttrType).(dwarf.Offset)
		if !ok {
			continue
		}
		t, err := dw.Type(off)
		if err != nil {
			return nil, err
		}
		p, ok := t.(*dwarf.PtrType)
		if !ok {
			return nil, fmt.Errorf("%s is not a pointer", name)
		}
		out[strings.TrimPrefix(name, "abi_")] = p.Type
	}
	return out, nil
}

// canon writes the canonical description of the types reachable from a root: sizes, member names, offsets, bit fields and member types, by name, each named type once.
type canon struct {
	// follow: the types that pointers point to are described too (the closure); without it a pointer is its target's name.
	follow bool
	lines  map[string]string
	anon   int
}

func (c *canon) ref(t dwarf.Type) string {
	switch x := t.(type) {
	case nil:
		return "void"
	case *dwarf.VoidType:
		return "void"
	case *dwarf.PtrType:
		if !c.follow {
			return "ptr(" + x.Type.String() + ")"
		}
		return "ptr(" + c.ref(x.Type) + ")"
	case *dwarf.QualType:
		return x.Qual + " " + c.ref(x.Type)
	case *dwarf.ArrayType:
		return fmt.Sprintf("[%d]%s", x.Count, c.ref(x.Type))
	case *dwarf.TypedefType:
		key := "typedef " + x.Name
		if _, ok := c.lines[key]; !ok {
			c.lines[key] = "" // placeholder against cycles
			c.lines[key] = c.ref(x.Type)
		}
		return x.Name
	case *dwarf.EnumType:
		key := "enum " + x.EnumName
		if x.EnumName == "" {
			c.anon++
			key = fmt.Sprintf("enum anon%d", c.anon)
		}
		if _, ok := c.lines[key]; !ok {
			var b strings.Builder
			fmt.Fprintf(&b, "size=%d {", x.Size())
			for _, v := range x.Val {
				fmt.Fprintf(&b, " %s=%d", v.Name, v.Val)
			}
			b.WriteString(" }")
			c.lines[key] = b.String()
		}
		return key
	case *dwarf.StructType:
		key := x.Kind + " " + x.StructName
		if x.StructName == "" {
			// an anonymous struct or union is part of its parent: described in place
			return c.body(x)
		}
		if _, ok := c.lines[key]; !ok {
			c.lines[key] = "" // placeholder against cycles
			c.lines[key] = c.body(x)
		}
		return key
	case *dwarf.FuncType:
		ps := make([]string, len(x.ParamType))
		for i, p := range x.ParamType {
			ps[i] = c.ref(p)
		}
		return "func(" + strings.Join(ps, ",") + ")" + c.ref(x.ReturnType)
	case *dwarf.DotDotDotType:
		return "..."
	}
	return fmt.Sprintf("%s(%d)", t.String(), t.Size())
}

func (c *canon) body(x *dwarf.StructType) string {
	var b strings.Builder
	fmt.Fprintf(&b, "size=%d", x.ByteSize)
	if x.Incomplete {
		b.WriteString(" incomplete")
	}
	b.WriteString(" {")
	for _, f := range x.Field {
		fmt.Fprintf(&b, " %d", f.ByteOffset)
		if f.BitSize > 0 {
			fmt.Fprintf(&b, ":%d@%d", f.BitSize, f.DataBitOffset)
		}
		fmt.Fprintf(&b, " %s %s;", f.Name, c.ref(f.Type))
	}
	b.WriteString(" }")
	return b.String()
}

// ABICommand prints the digests of an installation and, with pins, compares them with the pinned ones of the same major and profile.
func ABICommand(out io.Writer, pgConfig, cc, pins string) error {
	if pgConfig == "" {
		return errors.New("abi needs -pg-config")
	}
	a, err := ComputeABI(pgConfig, cc)
	if err != nil {
		return err
	}
	_, _ = io.WriteString(out, a.Text())
	if pins == "" {
		return nil
	}
	file := filepath.Join(pins, fmt.Sprintf("pg%d-%s.abi", a.Major, a.Profile))
	want, err := os.ReadFile(file) //nolint:gosec // the pin of the repository
	if err != nil {
		return fmt.Errorf("no pinned ABI digest for PostgreSQL %d, profile %s (%s): %w", a.Major, a.Profile, file, err)
	}
	return ComparePins(a, string(want))
}

// ComparePins says which roots differ from the pinned text (the output of Text).
func ComparePins(a ABIDigests, pinned string) error {
	pin := map[string]string{}
	for _, ln := range strings.Split(strings.ReplaceAll(pinned, "\r\n", "\n"), "\n") {
		if f := strings.Fields(ln); len(f) == 2 {
			pin[f[0]] = f[1]
		}
	}
	var bad []string
	for _, r := range AbiRoots {
		if pin[r] != a.Roots[r] {
			bad = append(bad, r)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("the ABI of this installation differs from the pinned one (PostgreSQL %d, %s): the layout of %s changed; a core patch must not change a struct that extensions see; if the change is intended, pin the new digests in the same reviewed change",
			a.Major, a.Profile, strings.Join(bad, ", "))
	}
	if pin["closure"] != a.Closure || pin["combined"] != a.Combined {
		return fmt.Errorf("the ABI of this installation differs from the pinned one (PostgreSQL %d, %s): a type that the structs reach through pointers changed (the structs themselves did not); if the change is intended, pin the new digests in the same reviewed change",
			a.Major, a.Profile)
	}
	return nil
}

// digest is the SHA-256 of the description, one line per named type in the order of their names.
func (c *canon) digest() string {
	keys := make([]string, 0, len(c.lines))
	for k := range c.lines {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		io.WriteString(h, k+" = "+c.lines[k]+"\n") //nolint:errcheck // a hash
	}
	return hex.EncodeToString(h.Sum(nil))
}
