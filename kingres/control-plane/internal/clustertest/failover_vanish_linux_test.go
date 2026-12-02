// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package clustertest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A server that vanished (its host drops every packet, no reset comes back) held the automatic failover back for a quarter
// of an hour: every call of the task to it waited for the kernel's connect timeout, three times over. The tests kill the
// server of a group's primary, then either leave it to refuse connections (the control: the kernel answers with a reset)
// or make every address of it drop connections, and read what the manager leader's failover does.

// blackhole binds host:port with a listen backlog of 0 and fills the accept queue, so that the kernel drops every further SYN: a connect to the
// address hangs until its own timeout, as a connect to a host that vanished. It needs no privilege. It returns what releases the socket.
func blackhole(t *testing.T, host string, port int) func() {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	sa := &syscall.SockaddrInet4{Port: port}
	copy(sa.Addr[:], net.ParseIP(host).To4())
	if err := syscall.Bind(fd, sa); err != nil {
		_ = syscall.Close(fd)
		t.Fatalf("binding %s:%d: %v", host, port, err)
	}
	if err := syscall.Listen(fd, 0); err != nil {
		_ = syscall.Close(fd)
		t.Fatal(err)
	}
	var held []net.Conn
	for i := 0; i < 4; i++ {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", host, port), 500*time.Millisecond); err == nil {
			held = append(held, c)
		}
	}
	return func() {
		for _, c := range held {
			_ = c.Close()
		}
		_ = syscall.Close(fd)
	}
}

type vanishRun struct {
	kill, decision, started, choose, writable time.Time
	steps                                     []string // "+12.3s step" lines of the task
	paused                                    string   // what the task says when it pauses
	acked, lost                               int      // rows acknowledged to the writers, and of them missing at the end
}

func (v vanishRun) at(x time.Time) string {
	if x.IsZero() {
		return "never"
	}
	return fmt.Sprintf("+%.1fs", x.Sub(v.kill).Seconds())
}

// logTime reads the time of the first line of the log that has msg.
func logTime(log, msg string) time.Time {
	for _, ln := range strings.Split(log, "\n") {
		if !strings.Contains(ln, `"msg":"`+msg+`"`) {
			continue
		}
		var l struct{ Time string }
		if json.Unmarshal([]byte(ln), &l) == nil {
			if tm, err := time.Parse(time.RFC3339Nano, l.Time); err == nil {
				return tm
			}
		}
	}
	return time.Time{}
}

// vanishedServer runs one case: kills the server of a group's primary, makes its addresses drop connections when drop is set, and polls the
// failover until the task has reached "Choose the standby" (or is finished, paused or failed), the writes work again, or the time is out.
func vanishedServer(t *testing.T, drop bool) vanishRun {
	c, port, pool := foClusterWith(t) // default lease settings
	leader := c.Leader()
	g, old, _ := foVictim(t, c)
	waitFacts(t, leader, g)
	autoEnable(t, leader, 1)
	time.Sleep(6 * time.Second)

	// The addresses of the victim: its servers, the client port and every instance of the catalog on its host.
	ports := []int{old.APIPort, old.IntPort, old.PGPort, port}
	fc := leader.ServicePG("fo")
	rows, err := fc.Query(context.Background(), `SELECT port FROM kingres.node WHERE host = $1`, old.Host)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p int
		_ = rows.Scan(&p)
		ports = append(ports, p)
	}
	rows.Close()
	_ = fc.Close(context.Background())

	var v vanishRun
	// Writers on every server: every row they were told is committed must be there at the end.
	w := startFoWriters(c.Nodes, port, pool)
	defer w.Stop()
	until(t, time.Minute, "rows acknowledged before the kill", func() bool { return w.count() > 40 })
	var mu sync.Mutex
	stop := make(chan struct{})
	var wg sync.WaitGroup
	// The probe: 32 rows through the leader's entry point succeed only when every group has a working primary.
	wg.Add(1)
	go func() {
		defer wg.Done()
		var id int64 = 900_000_000
		for {
			select {
			case <-stop:
				return
			default:
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			conn, err := foConn(ctx, leader, port, pool, "fo")
			if err == nil {
				var vals []string
				for i := 0; i < 32; i++ {
					id++
					vals = append(vals, fmt.Sprintf("(%d,'p')", id))
				}
				_, err = conn.Exec(ctx, `INSERT INTO items VALUES `+strings.Join(vals, ","))
				_ = conn.Close(context.Background())
			}
			cancel()
			mu.Lock()
			if err == nil && !v.kill.IsZero() && v.writable.IsZero() && time.Since(v.kill) > 5*time.Second {
				// The first success after the kill: a probe that was under way at the kill is not counted.
				v.writable = time.Now()
			}
			mu.Unlock()
			time.Sleep(500 * time.Millisecond)
		}
	}()
	time.Sleep(3 * time.Second)

	mu.Lock()
	v.kill = time.Now()
	mu.Unlock()
	foKillServer(old)
	if drop {
		seen := map[int]bool{}
		for _, p := range ports {
			if !seen[p] {
				seen[p] = true
				release := blackhole(t, old.Host, p)
				defer release()
			}
		}
	}

	last := ""
	deadline := time.Now().Add(6 * time.Minute)
	var pausedAt time.Time
	for time.Now().Before(deadline) {
		st, body := leader.Do("GET", "/failover", nil, nil)
		if st == 200 {
			cur := fmt.Sprint(body["state"])
			if id := body["taskId"]; id != nil {
				if st2, tb := leader.Do("GET", fmt.Sprintf("/tasks/%v", id), nil, nil); st2 == 200 {
					if p, ok := tb["progress"].(map[string]any); ok {
						cur += " / " + fmt.Sprint(p["currentStep"])
					}
					if tb["state"] == "paused" || tb["state"] == "failed" {
						b, _ := json.Marshal(body)
						b2, _ := json.Marshal(tb)
						cur += " / " + fmt.Sprint(tb["state"])
						mu.Lock()
						v.paused = string(b) + " TASK " + string(b2)
						mu.Unlock()
					}
				}
			}
			if cur != last {
				last = cur
				v.steps = append(v.steps, fmt.Sprintf("+%.1fs %s", time.Since(v.kill).Seconds(), cur))
				t.Logf("STEP +%.1fs %s", time.Since(v.kill).Seconds(), cur)
				if v.choose.IsZero() && (strings.Contains(cur, "Choose the standby") || strings.Contains(cur, "paused") || strings.Contains(cur, "failed")) {
					v.choose = time.Now()
				}
				if pausedAt.IsZero() && strings.Contains(cur, "paused") {
					pausedAt = time.Now()
				}
			}
		}
		mu.Lock()
		w, p := !v.writable.IsZero(), v.paused != ""
		mu.Unlock()
		// The control ends when the writes work; the vanished server when the task reached the choice and, if it paused, a while after.
		if drop && !v.choose.IsZero() && (p && time.Since(pausedAt) > 10*time.Second || w) {
			break
		}
		if !drop && w {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	acked := w.Stop()
	have := foReadIDs(t, leader, port, pool)
	v.acked = len(acked)
	for id := range acked {
		if !have[id] {
			v.lost++
		}
	}
	v.decision = logTime(leader.Log(), "automatic failover")
	v.started = logTime(leader.Log(), "automatic failover started")
	t.Logf("TIMELINE drop=%v: kill 0, decision %s, task started %s, choose %s, writable %s", drop, v.at(v.decision), v.at(v.started), v.at(v.choose), v.at(v.writable))
	t.Logf("paused: %s", v.paused)
	t.Logf("rows acknowledged %d, missing %d", v.acked, v.lost)
	return v
}

// The control: a server that is killed refuses connections at once (the kernel answers with a reset), as before the fix.
func TestAutomaticFailoverOfAServerThatWasKilled(t *testing.T) {
	v := vanishedServer(t, false)
	if v.decision.IsZero() || v.started.IsZero() {
		t.Fatalf("no automatic failover was decided or started (decision %s, started %s)", v.at(v.decision), v.at(v.started))
	}
	if d := v.started.Sub(v.decision); d > 10*time.Second {
		t.Errorf("the task started %s after the decision, want under 10 s", d)
	}
	if v.writable.IsZero() || v.writable.Sub(v.kill) > 3*time.Minute {
		t.Errorf("the writes did not work again within three minutes of the kill (%s)", v.at(v.writable))
	}
	if v.lost > 0 {
		t.Errorf("%d of the %d acknowledged rows are missing", v.lost, v.acked)
	}
}

// A server that vanished: the task starts within seconds of the decision, reaches the choice of the standby soon after, and completes without an
// operator (the data-loss verdict reads the age of the check at the last contact with the server, so a vanished server is judged like a crashed
// one; owner decision of 2026-12-02), though every connection to the server is dropped. The writes work again within 100 s of the kill.
func TestAutomaticFailoverOfAServerThatVanished(t *testing.T) {
	v := vanishedServer(t, true)
	if v.decision.IsZero() || v.started.IsZero() {
		t.Fatalf("no automatic failover was decided or started (decision %s, started %s)", v.at(v.decision), v.at(v.started))
	}
	if d := v.started.Sub(v.decision); d > 10*time.Second {
		t.Errorf("the task started %s after the decision, want under 10 s", d)
	}
	if v.choose.IsZero() || v.choose.Sub(v.kill) > 90*time.Second {
		t.Errorf("the task did not reach \"Choose the standby\" within 90 s of the kill (%s)", v.at(v.choose))
	}
	if v.paused != "" {
		t.Errorf("the task paused or failed, it needed an operator: %s", v.paused)
	}
	if v.writable.IsZero() || v.writable.Sub(v.kill) > 100*time.Second {
		t.Errorf("the writes did not work again within 100 s of the kill (%s)", v.at(v.writable))
	}
	if v.lost > 0 {
		t.Errorf("%d of the %d acknowledged rows are missing after the promotion", v.lost, v.acked)
	}
}
