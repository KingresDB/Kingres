// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/credstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/s3store/s3fake"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

func throwaway(t *testing.T, label string) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return label + "-" + hex.EncodeToString(b)
}

func putBody(t *testing.T, id, gen int64, c credstore.Credentials) []byte {
	t.Helper()
	b, err := json.Marshal(CredentialsPutRequest{RepositoryID: id, Generation: gen, Credentials: WireOf(c)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The call that carries a secret writes the sealed file at the generation, refuses a lower generation with the code older_generation, and says what a server holds without
// opening the file.
func TestTheCredentialCallsWriteTheFileAndNeverTakeAnOlderGeneration(t *testing.T) {
	w, _ := newWorker(t, engine.NewFake(), nil)
	secret := throwaway(t, "secret")
	c := credstore.Credentials{AccessKeyID: throwaway(t, "AK"), SecretAccessKey: secret}
	ctx := context.Background()

	var ce *internalapi.CallError
	r, err := w.HandleCall(ctx, CallCredentialsGeneration, []byte(`{"repositoryId":5}`))
	if g, ok := r.(CredentialsGenerationReply); err != nil || !ok || !g.Missing || g.Generation != 0 {
		t.Fatalf("a server with no file: %+v %v", r, err)
	}
	if _, err := w.HandleCall(ctx, CallCredentialsPut, putBody(t, 5, 3, c)); err != nil {
		t.Fatal(err)
	}
	got, gen, err := w.creds().Get(5)
	if err != nil || gen != 3 || got.SecretAccessKey != secret {
		t.Fatalf("what the server holds: %v %d %v", got, gen, err)
	}
	if r, _ = w.HandleCall(ctx, CallCredentialsGeneration, []byte(`{"repositoryId":5}`)); r.(CredentialsGenerationReply).Generation != 3 {
		t.Fatalf("%+v", r)
	}
	// the same generation writes again, a lower one is refused and the file is the one that was there
	if _, err := w.HandleCall(ctx, CallCredentialsPut, putBody(t, 5, 3, c)); err != nil {
		t.Fatalf("the call is not repeatable: %v", err)
	}
	other := credstore.Credentials{AccessKeyID: "x", SecretAccessKey: throwaway(t, "other")}
	_, err = w.HandleCall(ctx, CallCredentialsPut, putBody(t, 5, 2, other))
	if !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Code != "older_generation" {
		t.Fatalf("a lower generation: %v", err)
	}
	if got, gen, _ := w.creds().Get(5); gen != 3 || got.SecretAccessKey != secret {
		t.Fatalf("a refused generation changed the file: %d", gen)
	}
	// a body with a member that is not part of the call, and a repository that is not a number, are refused whole
	for _, body := range []string{`{"repositoryId":5,"generation":4,"credentials":{},"bogus":1}`, `{"repositoryId":0,"generation":4,"credentials":{}}`, `{"repositoryId":5,"generation":0,"credentials":{}}`} {
		if _, err := w.HandleCall(ctx, CallCredentialsPut, []byte(body)); !errors.As(err, &ce) || ce.Status != http.StatusBadRequest {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// No format of the secret document or of the request that carries it shows a key: a log line, an error and a %v print a placeholder.
func TestTheSecretDocumentOfTheWirePrintsAsAPlaceholder(t *testing.T) {
	secret, token := throwaway(t, "secret"), throwaway(t, "token")
	c := credstore.Credentials{AccessKeyID: "AKIA", SecretAccessKey: secret, SessionToken: token, SharedKey: []byte(throwaway(t, "shared"))}
	w := WireOf(c)
	req := CredentialsPutRequest{RepositoryID: 1, Generation: 2, Credentials: w}
	for _, v := range []any{w, &w, req, &req, c} {
		for _, text := range []string{fmt.Sprint(v), fmt.Sprintf("%v", v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v), fmt.Sprintf("%s", v)} { //nolint:gosimple // every verb is the point
			if strings.Contains(text, secret) || strings.Contains(text, token) || strings.Contains(text, "shared-") {
				t.Fatalf("a key is printed: %q", text)
			}
		}
	}
	// and the document round-trips on the wire, which is how a server gets the keys
	b, _ := json.Marshal(req)
	var back CredentialsPutRequest
	if err := json.Unmarshal(b, &back); err != nil || back.Credentials.Credentials().SecretAccessKey != secret || back.Credentials.SessionToken != token {
		t.Fatalf("the wire document lost the keys: %v", err)
	}
}

// A server that holds no keys of a bucket does not show up as a server that cannot reach it: the probe says credentialsMissing, and once the keys are there the same probe
// reaches the bucket (the fake of the test verifies the signature of every request).
func TestAProbeOfABucketSaysWhenTheServerHoldsNoKeys(t *testing.T) {
	fake := s3fake.New(t)
	dir := t.TempDir()
	eng := native.New(native.Options{DataDir: dir})
	w := &Worker{Self: "a", Engine: eng, Instances: fakeInstances{}, DataDir: dir}
	spec := RepoSpec{ID: 4, Name: "bucket", Kind: "s3", ClusterID: "c1", Encryption: engine.EncryptionNone,
		S3: &storeopen.S3Config{Endpoint: fake.URL(), Region: fake.Region, Bucket: fake.Bucket, PathStyle: true, AcknowledgeInsecureTransport: false}}
	res, err := w.Probe(context.Background(), ProbeRequest{Repo: spec})
	if err != nil || res.OK || len(res.Steps) != 1 || res.Steps[0].Name != "credentials" || !strings.Contains(res.Steps[0].Error, "credentialsMissing") {
		t.Fatalf("a server with no keys: %+v %v", res, err)
	}
	if _, err := w.PutCredentials(CredentialsPutRequest{RepositoryID: 4, Generation: 1, Credentials: WireOf(credstore.Credentials{AccessKeyID: fake.Access, SecretAccessKey: fake.Secret})}); err != nil {
		t.Fatal(err)
	}
	res, err = w.Probe(context.Background(), ProbeRequest{Repo: spec})
	if err != nil || !res.OK {
		t.Fatalf("with the keys: %+v %v", res, err)
	}
	if fake.AuthFailures() != 0 {
		t.Fatalf("%d requests were signed with keys that the store did not accept", fake.AuthFailures())
	}
}

type joinerPeers struct {
	got  []CredentialsPutRequest
	fail error
}

func (j *joinerPeers) PutCredentials(_ context.Context, _ string, req CredentialsPutRequest) error {
	if j.fail != nil {
		return j.fail
	}
	j.got = append(j.got, req)
	return nil
}
func (j *joinerPeers) CredentialGeneration(context.Context, string, int64) (CredentialsGenerationReply, error) {
	return CredentialsGenerationReply{}, nil
}

// A server that joins gets the keys of every repository that has them, at the generation the leader holds, and a repository for which the leader holds no file is left to the
// task; a join where the call fails is refused with the reason.
func TestAServerThatJoinsGetsTheKeysOfTheRepositoriesThatHaveThem(t *testing.T) {
	dir := t.TempDir()
	store := credstore.Store{Dir: dir}
	secret := throwaway(t, "secret")
	if err := store.Put(2, 4, credstore.Credentials{AccessKeyID: "AK", SecretAccessKey: secret}); err != nil {
		t.Fatal(err)
	}
	peers := &joinerPeers{}
	ids := func(context.Context) ([]int64, error) { return []int64{1, 2}, nil } // repository 1 has keys in the catalogue but this server holds no file
	if err := PutCredentialsToJoiner(context.Background(), peers, dir, "new", ids); err != nil {
		t.Fatal(err)
	}
	if len(peers.got) != 1 || peers.got[0].RepositoryID != 2 || peers.got[0].Generation != 4 || peers.got[0].Credentials.SecretAccessKey != secret {
		t.Fatalf("%+v", peers.got)
	}
	peers.fail = errors.New("the connection broke")
	err := PutCredentialsToJoiner(context.Background(), peers, dir, "new", ids)
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "repository 2") {
		t.Fatalf("%v", err)
	}
}
