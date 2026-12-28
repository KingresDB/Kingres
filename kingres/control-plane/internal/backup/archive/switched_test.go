// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// switched is segment 3 of 1 MiB segments (0x300000 to 0x400000) with a timeline left at 0/380000: the file up to there, then what only one server holds.
func switched(before, after byte) []byte {
	b := bytes.Repeat([]byte{before}, 1<<20)
	copy(b[0x80000:], bytes.Repeat([]byte{after}, 1<<19))
	return b
}

const seg3 = "000000010000000000000003"

func TestPushLetsGoTheEndOfATimelineThatTheArchiveHolds(t *testing.T) {
	at := func(lsn string) map[string]string {
		return map[string]string{"00000002.history": "1\t" + lsn + "\tx\n"}
	}
	const followed = "000000020000000000000003"
	for _, c := range []struct {
		name string
		// histories of the archive and of pg_wal
		archived, local map[string]string
		// the segment of a later timeline that pg_wal holds ("" none)
		later string
		file  []byte
		code  int
	}{
		{name: "what differs is after the switch point", archived: at("0/380000"), local: at("0/380000"), later: followed, file: switched(1, 3), code: 0},
		{name: "the later timeline has gone on", archived: at("0/380000"), local: at("0/380000"), later: "000000020000000000000007", file: switched(1, 3), code: 0},
		{name: "what differs is before the switch point", archived: at("0/380000"), local: at("0/380000"), later: followed, file: switched(4, 2), code: 1},
		{name: "a primary that is still on the timeline, a rejected promotion in the archive", archived: at("0/380000"), file: switched(1, 3), code: 1},
		{name: "a standby that fetched the history and did not follow", archived: at("0/380000"), local: at("0/380000"), file: switched(1, 3), code: 1},
		{name: "only an earlier segment of the later timeline", archived: at("0/380000"), local: at("0/380000"), later: "000000020000000000000002", file: switched(1, 3), code: 1},
		{name: "no history", later: followed, file: switched(1, 3), code: 1},
		{name: "the history is only in pg_wal", local: at("0/380000"), later: followed, file: switched(1, 3), code: 1},
		{name: "the timeline is left in a later segment", archived: at("0/500000"), local: at("0/500000"), later: followed, file: switched(1, 3), code: 1},
		{name: "another branch leaves the timeline later", archived: map[string]string{"00000002.history": "1\t0/380000\tx\n", "00000003.history": "1\t0/500000\tx\n"},
			local: at("0/380000"), later: followed, file: switched(1, 3), code: 1},
		{name: "pg_wal knows a later branch", archived: at("0/380000"), local: map[string]string{"00000003.history": "1\t0/500000\tx\n"}, later: followed,
			file: switched(1, 3), code: 1},
		{name: "the timeline is left where the segment begins", archived: at("0/300000"), local: at("0/300000"), later: followed, file: switched(1, 3), code: 1},
		{name: "a history that leaves another timeline", archived: map[string]string{"00000003.history": "1\t0/200000\tx\n2\t0/380000\tx\n"},
			local: map[string]string{"00000003.history": "1\t0/200000\tx\n2\t0/380000\tx\n"}, later: "000000030000000000000003", file: switched(1, 3), code: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, StateActive)
			ctx := context.Background()
			push := func(name string, content []byte, wal string) int {
				return r.h.Main(ctx, []string{"push", "--instance", "1", writeSeg(t, wal, name, content)})
			}
			for name, h := range c.archived {
				if code := push(name, []byte(h), t.TempDir()); code != 0 {
					t.Fatal(code, r.stderr.String())
				}
			}
			if code := push(seg3, switched(1, 2), t.TempDir()); code != 0 {
				t.Fatal(code, r.stderr.String())
			}
			wal := t.TempDir()
			for name, h := range c.local {
				writeSeg(t, wal, name, []byte(h))
			}
			if c.later != "" {
				writeSeg(t, wal, c.later, []byte("a"))
			}
			if code := push(seg3, c.file, wal); code != c.code {
				t.Fatalf("exit %d, want %d: %s", code, c.code, r.stderr.String())
			}
			// the archive keeps what it had
			dest := filepath.Join(t.TempDir(), "o")
			if err := r.archive().Fetch(ctx, seg3, dest); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(dest); !bytes.Equal(got, switched(1, 2)) {
				t.Fatal("the object of the archive changed")
			}
			if (ReadConflict(r.dataDir, 1) == "") != (c.code == 0) {
				t.Fatalf("the note of the conflict: %q", ReadConflict(r.dataDir, 1))
			}
		})
	}
}
