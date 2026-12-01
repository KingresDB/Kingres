// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/credstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// credRig is a rig whose two servers have a data directory each, as two machines do: the keys of a repository are a sealed file on every one of them.
func credRig(t *testing.T) *rig {
	t.Helper()
	f := engine.NewFake()
	r := newRig(t, f, f, f, map[int]string{0: "a", 1: "b"})
	r.workers["a"].DataDir = filepath.Join(r.dataDir, "server-a")
	r.workers["b"].DataDir = filepath.Join(r.dataDir, "server-b")
	r.tasks.DataDir = r.workers["a"].DataDir
	return r
}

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

// The task sends the file of the leader to every server at the generation and records what each server holds; the secret is in the sealed files and nowhere else.
func TestTheCredentialsTaskGivesEveryServerTheFileAtTheGeneration(t *testing.T) {
	r := credRig(t)
	secret, access := throwaway(t, "secret"), throwaway(t, "AK")
	c := credstore.Credentials{AccessKeyID: access, SecretAccessKey: secret, SharedKey: []byte(throwaway(t, "shared-key-material")[:32])}
	gen, err := catalog.ReserveGeneration(context.Background(), r.sys, r.repoID)
	if err != nil {
		t.Fatal(err)
	}
	if err := (credstore.Store{Dir: r.workers["a"].DataDir}).Put(r.repoID, gen, c); err != nil {
		t.Fatal(err)
	}

	tk := r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: gen})
	if tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	got, g, err := (credstore.Store{Dir: r.workers["b"].DataDir}).Get(r.repoID)
	if err != nil || g != gen || got.SecretAccessKey != secret || got.AccessKeyID != access || string(got.SharedKey) != string(c.SharedKey) {
		t.Fatalf("what the second server holds: gen %d %v", g, err)
	}
	if st := credServers(t, r); st["a"] != "ok" || st["b"] != "ok" || len(st) != 2 {
		t.Fatalf("what the repository says: %v", st)
	}

	// no secret in the task, its input, its detail, its steps or the row of the repository
	tj, _ := json.Marshal(tk)
	rj, _ := json.Marshal(r.repository())
	for _, text := range []string{string(tj), string(rj), string(tk.Input)} {
		for _, s := range []string{secret, access, string(c.SharedKey)} {
			if strings.Contains(text, s) {
				t.Fatalf("a key is in the task or the catalogue: %.200s", text)
			}
		}
	}
}

// A server that cannot be reached is shown as missing, the task fails with credentials_missing, and the same task finishes the work when the server is back; a server that
// holds a newer file than the task's keeps it.
func TestTheCredentialsTaskShowsAServerThatIsDownAsMissingAndLeavesANewerFile(t *testing.T) {
	r := credRig(t)
	a, b := credstore.Store{Dir: r.workers["a"].DataDir}, credstore.Store{Dir: r.workers["b"].DataDir}
	first := credstore.Credentials{AccessKeyID: "AK", SecretAccessKey: throwaway(t, "first")}
	if err := a.Put(r.repoID, 1, first); err != nil {
		t.Fatal(err)
	}
	r.down["b"] = true
	tk := r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 1})
	if tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "credentials_missing" {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if st := credServers(t, r); st["a"] != "ok" || st["b"] != "missing" {
		t.Fatalf("%v", st)
	}
	if _, err := b.Generation(r.repoID); err == nil {
		t.Fatal("the server that was down has a file")
	}
	r.down["b"] = false
	if tk = r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 1}); tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if st := credServers(t, r); st["b"] != "ok" {
		t.Fatalf("%v", st)
	}

	// b holds generation 5 (another administrator was ahead): the task of generation 2 leaves it alone
	newer := credstore.Credentials{AccessKeyID: "AK", SecretAccessKey: throwaway(t, "newer")}
	if err := b.Put(r.repoID, 5, newer); err != nil {
		t.Fatal(err)
	}
	if err := a.Put(r.repoID, 2, credstore.Credentials{AccessKeyID: "AK", SecretAccessKey: throwaway(t, "second")}); err != nil {
		t.Fatal(err)
	}
	if tk = r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 2}); tk.State != task.Done {
		t.Fatalf("%s %+v", tk.State, tk.Error)
	}
	if got, g, _ := b.Get(r.repoID); g != 5 || got.SecretAccessKey != newer.SecretAccessKey {
		t.Fatalf("a newer file was written over: generation %d", g)
	}
}

// The leader that runs the task must hold the file of the generation: a task that was started by an administrator on a server that lost its file, or that runs on a leader
// that never had it, says so and sends nothing.
func TestTheCredentialsTaskRefusesWhenTheLeaderDoesNotHoldTheGeneration(t *testing.T) {
	r := credRig(t)
	for name, gen := range map[string]int64{"no file at all": 1} {
		if tk := r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: gen}); tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "credentials_missing" {
			t.Fatalf("%s: %s %+v", name, tk.State, tk.Error)
		}
	}
	a := credstore.Store{Dir: r.workers["a"].DataDir}
	if err := a.Put(r.repoID, 1, credstore.Credentials{AccessKeyID: "AK", SecretAccessKey: "s"}); err != nil {
		t.Fatal(err)
	}
	if tk := r.run(KindCredentials, SubjectCredentials, "1", CredentialsInput{RepositoryID: r.repoID, Generation: 2}); tk.State != task.Failed || tk.Error == nil || tk.Error.Code != "credentials_missing" {
		t.Fatalf("a generation the leader does not hold: %s %+v", tk.State, tk.Error)
	}
	if _, err := (credstore.Store{Dir: r.workers["b"].DataDir}).Generation(r.repoID); err == nil {
		t.Fatal("a refused task sent a file")
	}
}
