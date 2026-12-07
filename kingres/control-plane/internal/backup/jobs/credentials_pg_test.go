// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

func credServers(t *testing.T, r *rig) map[string]string {
	t.Helper()
	var got []CredentialServer
	if err := json.Unmarshal(r.repository().CredServers, &got); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, s := range got {
		out[s.ServerID] = s.State
	}
	return out
}

func credRig(t *testing.T, states map[string]string) *rig {
	t.Helper()
	f := engine.NewFake()
	r := newRig(t, f, f, f, map[int]string{0: "a", 1: "b"})
	if err := catalog.SetSecretRefs(context.Background(), r.sys, r.repoID, "s-s3test", "s-keytest"); err != nil {
		t.Fatal(err)
	}
	r.tasks.SecretServers = func(_ context.Context, id string) ([]CredentialServer, error) {
		var out []CredentialServer
		for _, s := range []string{"a", "b"} {
			st := states[s]
			if st == "" {
				st = "ok"
			}
			out = append(out, CredentialServer{ServerID: s, State: st, Generation: 1})
		}
		return out, nil
	}
	return r
}

// The task asks the store which servers hold the secrets of the repository and records the answer; it carries no key in its input, its detail, its steps or the row.
func TestTheCredentialsTaskRecordsWhatTheStoreSaysEveryServerHolds(t *testing.T) {
	r := credRig(t, nil)
	tk := r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 1})
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if st := credServers(t, r); st["a"] != "ok" || st["b"] != "ok" || len(st) != 2 {
		t.Fatalf("what the repository says: %v", st)
	}
	tj, _ := json.Marshal(tk)
	rj, _ := json.Marshal(r.repository())
	for _, text := range []string{string(tj), string(rj), string(tk.Input)} {
		if strings.Contains(strings.ToLower(text), "secretaccesskey") || strings.Contains(text, "sharedKey") {
			t.Fatalf("a key field is in the task or the catalogue: %.200s", text)
		}
	}
}

// A server that does not hold the keys is shown with the state the store reports, the task fails with credentials_missing, and the same task finishes when the store has
// brought the server level.
func TestTheCredentialsTaskShowsAServerThatLacksTheKeysAndFinishesWhenItHasThem(t *testing.T) {
	states := map[string]string{"b": "unreachable"}
	r := credRig(t, states)
	tk := r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 1})
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "credentials_missing" {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if st := credServers(t, r); st["a"] != "ok" || st["b"] != "unreachable" {
		t.Fatalf("%v", st)
	}
	states["b"] = "behind"
	if tk = r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 1}); tk.State != task.Failed {
		t.Fatalf("a server that is behind: %s", tk.State)
	}
	if st := credServers(t, r); st["b"] != "older" {
		t.Fatalf("%v", st)
	}
	delete(states, "b")
	if tk = r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 1}); tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if st := credServers(t, r); st["b"] != "ok" {
		t.Fatalf("%v", st)
	}
}

// A repository with no secrets, or a server that cannot read the store, ends the task with credentials_missing and records nothing.
func TestTheCredentialsTaskRefusesWhenTheRepositoryHasNoSecrets(t *testing.T) {
	r := credRig(t, nil)
	if err := r.sys.QueryRow(context.Background(), `UPDATE kingres_cp.backup_repository SET s3_secret_id = '', key_secret_id = '' WHERE id = $1 RETURNING id`, r.repoID).Scan(new(int64)); err != nil {
		t.Fatal(err)
	}
	if tk := r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 1}); tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "credentials_missing" {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
}
