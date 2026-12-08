// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clusterupgrade

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The image run (kind KindImage; design kubernetes-upgrade-image-run.md, section 4). Nothing is installed by the run: a controller outside kingresd (the operator on Kubernetes)
// replaces the pod of the server that the run says it waits for, and the run goes on when that server's own kingresd reports the target version.

// awaitRE reads the marker that the step publishes in the detail of the task.
var awaitRE = regexp.MustCompile(`\[awaiting (\S+) since (\S+)\]`)

// Awaiting is what an image run waits for now: the server whose image is to be replaced, and the identity of this wait. Since changes with every pause and every resume (the
// detail of the task is replaced), so a reader that took Since earlier can tell a later wait from the one it saw.
type Awaiting struct {
	Server string
	Since  time.Time
}

// ParseAwaiting reads the marker from the detail of a task. The caller must ask only for a task that is running or pending: a paused, failed, cancelled or finished task has
// another detail, and so no marker, which is the guard that the operator relies on.
func ParseAwaiting(detail string) (Awaiting, bool) {
	m := awaitRE.FindStringSubmatch(detail)
	if m == nil {
		return Awaiting{}, false
	}
	t, err := time.Parse(time.RFC3339, m[2])
	if err != nil {
		return Awaiting{}, false
	}
	return Awaiting{Server: m[1], Since: t.UTC()}, true
}

// awaitMarker is the text of the marker.
func awaitMarker(server string, since time.Time) string {
	return fmt.Sprintf("[awaiting %s since %s]", server, since.UTC().Format(time.RFC3339))
}

// awaitImage is the step that takes the place of the install of the package run. The first time it runs it makes the checks of the install (a cancel is taken, the manager
// leader's server stays last, the state of the cluster becomes mixed); after that it only reads the server. It ends with a wait of one poll (task.Later) that carries the marker,
// until the server reports the target, and pauses when that takes longer than the await timeout.
func (r *run) awaitImage(ctx context.Context, env *task.Env, position int, s Server) error {
	wk := waitKey("await-image", s.ID)
	_, started := waitStamp(env, wk)
	h, err := r.d.Cluster.Observe(ctx, s)
	if err == nil && h.Reachable && h.VersionIsTarget {
		return nil // a server that runs the target needs nothing: a second run to the same target, or a resume after the pod was replaced
	}
	if err == nil && h.StoppedOnPurpose {
		return task.Pause(fmt.Sprintf("server %s is stopped on purpose. An upgrade does not start it. Start it, then resume the run.", s.ID))
	}
	if !started {
		if env.CancelRequested(ctx) && !strings.HasPrefix(env.Task.Mark, markCommittedPrefix) {
			return &failure{code: task.CodeCanceled, msg: "the run was canceled before the wait for server " + s.ID + " began"}
		}
		if err := r.leaderOrder(ctx, env, position, s); err != nil {
			return err
		}
		if err := r.d.Cluster.MarkMixed(ctx, r.in.Version); err != nil {
			return fmt.Errorf("recording the state of the cluster: %w", err)
		}
	}
	since := r.waitSince(env, wk)
	if !r.d.Clock.Now().Before(since.Add(r.d.Timing.awaitTimeout())) {
		last := "it does not answer"
		if err != nil {
			last = err.Error()
		} else if h.Reachable {
			last = "it runs another version"
		}
		return task.Pause(fmt.Sprintf("server %s did not run the new image within %s (%s). The next server is not touched. Look at its pod (the image may not be pulled, or the new pod does not start), then resume the run.", s.ID, r.d.Timing.awaitTimeout(), last))
	}
	return r.later(wk, since, fmt.Sprintf("waiting for server %s to run the new image %s", s.ID, awaitMarker(s.ID, since)))
}
