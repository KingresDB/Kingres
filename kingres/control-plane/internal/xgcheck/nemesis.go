// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The fault tooling of the test plan (T4). It is code: running it is an owner step. Every action that changes the cluster refuses to start unless the
// owner's go-ahead file exists (the same file as the benchmark and chaos harness: KINGRES_BENCH_GO_FILE, by default ~/.kingres-bench-go).

// GoAheadPath is the file the owner makes to allow fault, chaos and benchmark runs.
func GoAheadPath() string {
	if p := os.Getenv("KINGRES_BENCH_GO_FILE"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".kingres-bench-go")
}

// RequireGoAhead returns an error unless the go-ahead file exists and is not empty.
func RequireGoAhead() error {
	fi, err := os.Stat(GoAheadPath())
	if err != nil || fi.Size() == 0 {
		return fmt.Errorf("refused: the owner has not allowed fault, chaos or benchmark runs (no go-ahead file at %s, or it is empty)", GoAheadPath())
	}
	return nil
}

// FaultCase is one line of T4 of the test plan, with how this tooling covers it.
type FaultCase struct {
	ID      string
	Title   string
	How     string // the schedule item or the script that does it
	Verdict string
}

// FaultCatalogue lists the fault cases of T4 (and the two hard gates of the plan's revision 2) with the tool that covers each.
func FaultCatalogue() []FaultCase {
	return []FaultCase{
		{"F1", "kill the origin between PREPARE of the first and of the last participant", "origin-kill:after_first_prepare (session fault point, kills the origin backend; the postmaster restarts the node)", "T3 history: atomicity, no cycle, no lost write, indeterminate bound"},
		{"F2", "kill the origin after the decision and before COMMIT PREPARED", "origin-kill:after_log, origin-kill:after_commit, origin-kill:between_commit_prepared", "T3 history; recovery must finish the in-doubt transactions (quiet check)"},
		{"F3", "kill a participant primary before and after PREPARE", "origin-hold:before_prepare|after_prepare + kill-node:N (the origin waits at the point, the driver kills the participant, then lets it go)", "T3 history"},
		{"F4", "failover of a group while a prepared cross-group transaction holds the gate (hard gate F3 of the design)", "faults/f3-gate-after-failover.sh (a standby of one group, a prepared transaction held at after_prepare, promotion, then the checks of the gate on the new primary)", "the script's own verdict: the gate lock is held by the prepared transaction on the new primary, a new cross-group transaction waits or fails with 40001 and never reads around it"},
		{"F5", "network cut between the origin and one group during the late check", "cut:N@T and heal:N@T (a proxy per node; cluster.sh with XG_PROXY=1 registers the nodes through the proxies)", "T3 history"},
		{"F6", "a gate holder that never finishes", "hold-gate:G@T:D (a session that takes the gates of group G and sleeps D)", "waiters get 40001 after xg_gate_timeout; xg_status() names the holder; T3 history"},
		{"F7", "recovery interval jitter", "XG_RECOVERY_INTERVAL of cluster.sh and restart-node actions", "T3 history"},
		{"F8", "restart of every server", "restart-all@T", "T3 history"},
		{"F9", "a standby promoted with an old counter value under asynchronous replication (outside assumption A4)", "faults/f9-async-promote.sh", "the checker may report a loss; nothing else may break (the run records it, as dtx_incident does)"},
		{"F10", "the origin lost after PREPARE with its decision log unreachable (the in-doubt bound of section 8)", "faults/f10-indoubt-unbounded.sh", "gates stay, waiters get 40001 after xg_gate_timeout, xg_status() names the gid"},
	}
}

// PrintFaultPlan prints the catalogue and the way to run it.
func PrintFaultPlan(w io.Writer) {
	fmt.Fprintln(w, "Fault cases of the test plan T4 (code and tooling; a run needs the owner's go-ahead file", GoAheadPath()+")")
	for _, f := range FaultCatalogue() {
		fmt.Fprintf(w, "\n%s  %s\n    how:     %s\n    verdict: %s\n", f.ID, f.Title, f.How, f.Verdict)
	}
	fmt.Fprintln(w, "\nSchedule grammar of `run -faults`: item[,item...], item = action[:arg[:arg]][@offset]; offsets are Go durations from the start of the run.")
	fmt.Fprintln(w, "  origin-kill:POINT[:P]   with probability P (default 0.01) a transaction of a worker session runs with kingres_shard.fault_injection = 'POINT:kill'")
	fmt.Fprintln(w, "  origin-hold:POINT@T:N   at T, one transaction waits at POINT, the node N is killed while it waits, then it is let go")
	fmt.Fprintln(w, "  kill-node:N@T | stop-node:N@T | start-node:N@T | restart-node:N@T | restart-all@T | cut:N@T | heal:N@T")
	fmt.Fprintln(w, "  hold-gate:G@T:D         a session takes the gates of group G (and one more group) at T and holds them for D")
	fmt.Fprintln(w, "  Any offset T can be T*P: first at T, then every P (for example kill-node:r@20s*60s,start-node:r@40s*60s; r is a random node). Spread the faults over the whole run. r1, r2, ... are random nodes drawn once per repetition and shared by the actions that name them (start-node:r1 restarts what kill-node:r1 killed).")
}

// FaultStep is one parsed item of a schedule.
type FaultStep struct {
	Action string
	Args   []string
	At     time.Duration
	// Every, when not zero, repeats the action at this interval after At (the offset "10s*30s": first at 10 s, then every 30 s).
	Every time.Duration
}

// ParseFaults parses the schedule grammar printed by PrintFaultPlan.
func ParseFaults(spec string) ([]FaultStep, error) {
	var out []FaultStep
	if strings.TrimSpace(spec) == "" {
		return nil, nil
	}
	for _, item := range strings.Split(spec, ",") {
		item = strings.TrimSpace(item)
		var st FaultStep
		head, tail := item, ""
		if i := strings.Index(item, "@"); i >= 0 {
			head, tail = item[:i], item[i+1:]
		}
		parts := strings.Split(head, ":")
		st.Action, st.Args = parts[0], parts[1:]
		if tail != "" {
			// the first colon after the offset separates the offset from further arguments (hold-gate:G@T:D)
			offs := tail
			if j := strings.Index(tail, ":"); j >= 0 {
				offs = tail[:j]
				st.Args = append(st.Args, strings.Split(tail[j+1:], ":")...)
			}
			if k := strings.Index(offs, "*"); k >= 0 {
				e, err := time.ParseDuration(offs[k+1:])
				if err != nil || e <= 0 {
					return nil, fmt.Errorf("fault item %q: repeat interval", item)
				}
				st.Every, offs = e, offs[:k]
			}
			d, err := time.ParseDuration(offs)
			if err != nil {
				return nil, fmt.Errorf("fault item %q: offset: %w", item, err)
			}
			st.At = d
		}
		switch st.Action {
		case "origin-kill", "origin-hold", "kill-node", "stop-node", "start-node", "restart-node", "restart-all", "cut", "heal", "hold-gate":
		default:
			return nil, fmt.Errorf("fault item %q: unknown action %q", item, st.Action)
		}
		out = append(out, st)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out, nil
}

// FaultNemesis runs a schedule. ScriptDir holds faults.sh; the environment XG_PG, XG_DIR, XG_NODES (and XG_PORT) of cluster.sh must be set.
type FaultNemesis struct {
	Steps     []FaultStep
	ScriptDir string
	DryRun    bool
	Log       func(string, ...any)

	mu       sync.Mutex
	wg       sync.WaitGroup
	cancel   context.CancelFunc
	killProb map[string]float64
	holdFile string
	holdPend string
	picked   map[string]int
}

// NewFaultNemesis refuses without the go-ahead (unless dry).
func NewFaultNemesis(steps []FaultStep, scriptDir string, dry bool, log func(string, ...any)) (*FaultNemesis, error) {
	if !dry {
		if err := RequireGoAhead(); err != nil {
			return nil, err
		}
	}
	if log == nil {
		log = func(string, ...any) {}
	}
	n := &FaultNemesis{Steps: steps, ScriptDir: scriptDir, DryRun: dry, Log: log, killProb: map[string]float64{}}
	for _, s := range steps {
		if s.Action == "origin-kill" {
			p := 0.01
			if len(s.Args) > 1 {
				if v, err := strconv.ParseFloat(s.Args[1], 64); err == nil {
					p = v
				}
			}
			if len(s.Args) == 0 {
				return nil, fmt.Errorf("origin-kill needs a fault point")
			}
			n.killProb[s.Args[0]] = p
		}
	}
	return n, nil
}

func (n *FaultNemesis) sh(args ...string) error {
	cmd := exec.Command("bash", append([]string{filepath.Join(n.ScriptDir, "faults.sh")}, args...)...)
	if n.DryRun {
		n.Log("dry run: bash faults.sh %s", strings.Join(args, " "))
		return nil
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("faults.sh %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Start launches the timed actions.
func (n *FaultNemesis) Start(ctx context.Context, env *Env) error {
	c, cancel := context.WithCancel(ctx)
	n.cancel = cancel
	start := time.Now()
	for _, st := range n.Steps {
		st := st
		switch st.Action {
		case "origin-kill":
			continue // per transaction, see SessionInit
		}
		n.wg.Add(1)
		go func() {
			defer n.wg.Done()
			for k := 0; ; k++ {
				at := st.At + time.Duration(k)*st.Every
				select {
				case <-c.Done():
					return
				case <-time.After(at - time.Since(start)):
				}
				n.Log("fault at %s: %s %v", time.Since(start).Round(time.Millisecond), st.Action, st.Args)
				var err error
				switch st.Action {
				case "kill-node", "stop-node", "start-node", "restart-node", "cut", "heal":
					if len(st.Args) < 1 {
						err = fmt.Errorf("%s needs a node", st.Action)
					} else {
						node := st.Args[0]
						if node == "r" { // a random node
							node = strconv.Itoa(1 + rand.Intn(len(env.Cluster.DSNs)))
						}
						err = n.sh(st.Action, node)
					}
				case "restart-all":
					for i := 1; i <= len(env.Cluster.DSNs); i++ {
						if err = n.sh("restart-node", strconv.Itoa(i)); err != nil {
							break
						}
						time.Sleep(3 * time.Second)
					}
				case "hold-gate":
					err = n.holdGate(c, env, st)
				case "origin-hold":
					err = n.originHold(c, env, st)
				}
				if err != nil {
					n.Log("fault %s failed: %v", st.Action, err)
				}
				if st.Every == 0 {
					return
				}
			}
		}()
	}
	return nil
}

// pickNode resolves a node argument: a number is itself; "r" is a random node drawn every time; "r1", "r2", ... are random nodes that are drawn once per
// repetition k and shared by every action that names them, so that start-node:r1 starts the node that kill-node:r1 killed in the same repetition.
func (n *FaultNemesis) pickNode(arg string, k, nodes int) string {
	if len(arg) == 0 || arg[0] != 'r' {
		return arg
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if arg == "r" {
		return strconv.Itoa(1 + rand.Intn(nodes))
	}
	if n.picked == nil {
		n.picked = map[string]int{}
	}
	key := fmt.Sprintf("%s#%d", arg, k)
	v, ok := n.picked[key]
	if !ok {
		v = 1 + rand.Intn(nodes)
		n.picked[key] = v
	}
	return strconv.Itoa(v)
}

// Stop waits for the actions and heals every cut.
func (n *FaultNemesis) Stop(env *Env) error {
	if n.cancel != nil {
		n.cancel()
	}
	n.wg.Wait()
	for i := 1; i <= len(env.Cluster.DSNs); i++ {
		_ = n.sh("heal", strconv.Itoa(i))
		_ = n.sh("start-node", strconv.Itoa(i)) // a node that the schedule stopped must be back for the final read
	}
	return nil
}

// SessionInit returns the fault point to set for the next transaction of a session, or "".
func (n *FaultNemesis) SessionInit(worker int, rng *rand.Rand) string {
	if n.DryRun {
		return "" // a dry run injects nothing
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for point, p := range n.killProb {
		if rng.Float64() < p {
			return fmt.Sprintf("SET kingres_shard.fault_injection = '%s:kill'", point)
		}
	}
	if n.holdPend != "" && worker == 0 {
		f := n.holdPend
		n.holdPend = ""
		return fmt.Sprintf("SET kingres_shard.fault_injection = '%s'", f)
	}
	return ""
}

// holdGate opens a session that takes the gates of two groups and keeps them for the duration given as the last argument.
func (n *FaultNemesis) holdGate(ctx context.Context, env *Env, st FaultStep) error {
	if len(st.Args) < 2 {
		return fmt.Errorf("hold-gate:G@T:D needs a group and a duration")
	}
	d, err := time.ParseDuration(st.Args[1])
	if err != nil {
		return err
	}
	if n.DryRun {
		n.Log("dry run: hold the gates of group %s for %s", st.Args[0], d)
		return nil
	}
	db, err := connect(ctx, env.Cluster.DSNs[0])
	if err != nil {
		return err
	}
	defer db.Close(context.Background())
	g, _ := strconv.Atoi(st.Args[0])
	env.Cluster.mu.RLock()
	var k1, k2 = -1, -1
	for k, grp := range env.Cluster.listGroup {
		if grp == g && k1 < 0 {
			k1 = k
		}
		if grp != g && k2 < 0 {
			k2 = k
		}
	}
	env.Cluster.mu.RUnlock()
	if k1 < 0 || k2 < 0 {
		return fmt.Errorf("no keys for group %d", g)
	}
	for _, sql := range []string{"BEGIN ISOLATION LEVEL SERIALIZABLE", "SET LOCAL kingres_shard.cross_group = on",
		fmt.Sprintf("UPDATE public.xg_list SET l = l WHERE id = %d", k1), fmt.Sprintf("UPDATE public.xg_list SET l = l WHERE id = %d", k2)} {
		if _, err := db.Exec(ctx, sql); err != nil {
			return err
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
	_, _ = db.Exec(context.Background(), "ROLLBACK")
	return nil
}

// originHold makes the next transaction of worker 0 wait at a fault point, kills the node named in the arguments while it waits, then releases it.
func (n *FaultNemesis) originHold(ctx context.Context, env *Env, st FaultStep) error {
	if len(st.Args) < 2 {
		return fmt.Errorf("origin-hold:POINT@T:N needs a point and a node")
	}
	if n.DryRun {
		n.Log("dry run: hold an origin at %s and kill node %s", st.Args[0], st.Args[1])
		return nil
	}
	f := filepath.Join(os.TempDir(), fmt.Sprintf("xg-hold-%d", time.Now().UnixNano()))
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		return err
	}
	defer os.Remove(f)
	defer os.Remove(f + ".reached")
	n.mu.Lock()
	n.holdPend = fmt.Sprintf("%s:wait:%s", st.Args[0], f)
	n.mu.Unlock()
	for i := 0; i < 600; i++ { // the fault point creates f.reached when a backend waits
		if _, err := os.Stat(f + ".reached"); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	err := n.sh("kill-node", st.Args[1])
	_ = os.Remove(f)
	time.Sleep(2 * time.Second)
	return err
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------
// the proxy that cuts the traffic between the nodes (F5)

// RunProxy forwards listen to target until ctx ends. While the control file exists the proxy is cut: its open connections are closed and new ones
// are closed at once. A cut is made by creating the file, healed by removing it (faults.sh cut and heal).
func RunProxy(ctx context.Context, listen, target, ctl string) error {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	var mu sync.Mutex
	conns := map[net.Conn]bool{}
	go func() { // close everything while cut
		for ctx.Err() == nil {
			time.Sleep(50 * time.Millisecond)
			if _, err := os.Stat(ctl); err == nil {
				mu.Lock()
				for c := range conns {
					c.Close()
					delete(conns, c)
				}
				mu.Unlock()
			}
		}
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if _, err := os.Stat(ctl); err == nil {
			c.Close()
			continue
		}
		up, err := net.DialTimeout("tcp", target, 5*time.Second)
		if err != nil {
			c.Close()
			continue
		}
		mu.Lock()
		conns[c], conns[up] = true, true
		mu.Unlock()
		go func() {
			_, _ = io.Copy(up, c)
			up.Close()
			c.Close()
		}()
		go func() {
			_, _ = io.Copy(c, up)
			up.Close()
			c.Close()
		}()
	}
}
