// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds/repocredstest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/crypt"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreplan"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/s3store/s3fake"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/schedule"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
)

func throwaway(t *testing.T, label string) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return label + "-" + hex.EncodeToString(b)
}

// withTasks gives the service the starter that records and the topology of two servers, and names this server a.
func withTasks(s *service.Service) *recorder {
	rec := &recorder{}
	s.Tasks, s.Topology, s.ServerID = rec, topo{0: "a", 1: "b"}, "a"
	return rec
}

// rowText is everything the catalogue keeps of the repositories, as text: the test looks for a key in it.
func rowText(t *testing.T, sys *pgx.Conn) string {
	t.Helper()
	var all string
	if err := sys.QueryRow(context.Background(), `SELECT COALESCE(string_agg(row_to_json(r)::text, E'\n'), '') FROM kingres_cp.backup_repository r`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

func s3Request(f *s3fake.Fake, name, mode string) service.CreateRepositoryRequest {
	return service.CreateRepositoryRequest{Name: name, Kind: "s3", Encryption: mode,
		S3: &storeopen.S3Config{Endpoint: f.URL(), Region: f.Region, Bucket: f.Bucket, PathStyle: true, CAPEM: f.CAPEM()}}
}

// A repository in a bucket is made with no keys, takes its keys with setBackupRepositoryCredentials and is written to with them: the identity file is in the bucket, signed with
// the keys that were given, and a key that the store refuses is told at once and without the key.
func TestABucketTakesItsKeysAndIsAdoptedWithThem(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := withTasks(s)
	fake := s3fake.NewTLS(t)

	r, err := s.CreateRepository(ctx, s3Request(fake, "offsite", ""), "tester")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	if r["kind"] != "s3" || r["state"] != "new" || r["credentialsMissing"] != true || r["s3"].(*storeopen.S3Config).Bucket != fake.Bucket {
		t.Fatalf("%v", r)
	}
	if _, ok := r["recoverySheet"]; ok || len(rec.got) != 0 {
		t.Fatalf("an unencrypted bucket has no sheet and nothing to send: %v %d", r, len(rec.got))
	}
	if fake.Has(repo.IdentityKey) {
		t.Fatal("the bucket was written to before there were keys")
	}

	// a key that the store does not accept is refused with a text that does not hold it, and nothing is started
	wrong := throwaway(t, "wrong-secret")
	_, err = s.SetCredentials(ctx, id, service.CredentialsRequest{AccessKeyID: fake.Access, SecretAccessKey: wrong}, "tester")
	if !errors.Is(err, service.ErrUnreachable) || strings.Contains(err.Error(), wrong) || len(rec.got) != 0 {
		t.Fatalf("%v (tasks %d)", err, len(rec.got))
	}
	if fake.AuthFailures() == 0 {
		t.Fatal("the store was never asked: nothing was checked")
	}

	// the right keys: the generation moves on, the identity file is in the bucket and a task is started that names the repository and the generation
	tk, err := s.SetCredentials(ctx, id, service.CredentialsRequest{AccessKeyID: fake.Access, SecretAccessKey: fake.Secret}, "tester")
	if err != nil || tk.Kind != jobs.KindCredentials || tk.SubjectType != jobs.SubjectCredentials || tk.SubjectID != "1" {
		t.Fatalf("%+v %v", tk, err)
	}
	in := rec.got[0].input.(jobs.CredentialsInput)
	if in.RepositoryID != id || in.Generation != 1 {
		t.Fatalf("the task input: %+v", in)
	}
	if !fake.Has(repo.IdentityKey) {
		t.Fatalf("the identity file is not in the bucket: %v", fake.Keys())
	}
	got, err := s.Repository(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	creds := got["credentials"].(map[string]any)
	servers := creds["servers"].([]map[string]any)
	if creds["generation"] != int64(1) || creds["changedBy"] != "tester" || len(servers) != 2 || servers[0]["state"] != "ok" || servers[1]["state"] != "missing" || got["credentialsMissing"] != true {
		t.Fatalf("what the repository shows of its keys: %v", got["credentials"])
	}

	// no key is in the catalogue, in what the service answers, in a task input or in the file on disk
	text := rowText(t, sys)
	b, _ := json.Marshal(got)
	file, err := os.ReadFile(filepath.Join(archive.SecretsDir(dataDir), refsOf(t, s, id).S3+".active.sealed"))
	if err != nil {
		t.Fatal(err)
	}
	inJSON, _ := json.Marshal(rec.got[0])
	for _, hay := range []string{text, string(b), string(file), string(inJSON), err2s(err)} {
		for _, key := range []string{fake.Secret, wrong} {
			if strings.Contains(hay, key) {
				t.Fatalf("a key is in %.100s", hay)
			}
		}
	}
	// the sealed file opens on this server and holds what was given
	c, gen, err := heldS3(t, s, dataDir, id, fake)
	if err != nil || gen < 1 || c.SecretAccessKey != fake.Secret { // the generation of the store counts every stage, also the one of the wrong keys that the check refused (the catalogue shows the number of changes)
		t.Fatalf("%d %v", gen, err)
	}
	// a repository that is a directory has no keys, and one that does not exist is not found
	if _, err := s.SetCredentials(ctx, 99, service.CredentialsRequest{AccessKeyID: "a", SecretAccessKey: "b"}, "t"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("%v", err)
	}
	dir := filepath.Join(dataDir, "plain")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "plain", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	var ve *service.ValidationError
	if _, err := s.SetCredentials(ctx, d["id"].(int64), service.CredentialsRequest{AccessKeyID: "a", SecretAccessKey: "b"}, "t"); !errors.As(err, &ve) {
		t.Errorf("keys for a directory: %v", err)
	}
	if _, ok := d["credentials"]; ok {
		t.Errorf("a directory shows keys: %v", d)
	}
}

func err2s(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// The keys that are given are checked for what they are before anything is sealed: a value with a space, a control character or a length that no store has is a validation
// error that names the field and never the value.
func TestTheKeysAreCheckedAndNoRefusalRepeatsThem(t *testing.T) {
	s, _, _ := newService(t)
	ctx := context.Background()
	withTasks(s)
	fake := s3fake.NewTLS(t)
	r, err := s.CreateRepository(ctx, s3Request(fake, "offsite", ""), "t")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	spaced := "with a space " + throwaway(t, "x")
	for name, req := range map[string]service.CredentialsRequest{
		"no key id":    {SecretAccessKey: "b"},
		"no secret":    {AccessKeyID: "a"},
		"a space":      {AccessKeyID: "a", SecretAccessKey: spaced},
		"a control":    {AccessKeyID: "a", SecretAccessKey: "x\x01y"},
		"too long":     {AccessKeyID: strings.Repeat("a", 300), SecretAccessKey: "b"},
		"long session": {AccessKeyID: "a", SecretAccessKey: "b", SessionToken: strings.Repeat("t", 5000)},
	} {
		var ve *service.ValidationError
		_, err := s.SetCredentials(ctx, id, req, "t")
		if !errors.As(err, &ve) || strings.Contains(err.Error(), "with a space") || strings.Contains(err.Error(), "x\x01y") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, req := range map[string]service.CreateRepositoryRequest{
		"no s3 member":             {Name: "x", Kind: "s3"},
		"plain http, not acked":    {Name: "x", Kind: "s3", S3: &storeopen.S3Config{Endpoint: "http://10.20.30.40:9000", Region: "r", Bucket: "bucket-one"}},
		"an endpoint with a path":  {Name: "x", Kind: "s3", S3: &storeopen.S3Config{Endpoint: "https://s3.example/bucket", Region: "r", Bucket: "bucket-one"}},
		"a user in the endpoint":   {Name: "x", Kind: "s3", S3: &storeopen.S3Config{Endpoint: "https://u:p@s3.example", Region: "r", Bucket: "bucket-one"}},
		"no region":                {Name: "x", Kind: "s3", S3: &storeopen.S3Config{Endpoint: "https://s3.example", Bucket: "bucket-one"}},
		"a bad bucket":             {Name: "x", Kind: "s3", S3: &storeopen.S3Config{Endpoint: "https://s3.example", Region: "r", Bucket: "Bad_Bucket"}},
		"a prefix with ..":         {Name: "x", Kind: "s3", S3: &storeopen.S3Config{Endpoint: "https://s3.example", Region: "r", Bucket: "bucket-one", Prefix: "a/../b"}},
		"a CA that is not":         {Name: "x", Kind: "s3", S3: &storeopen.S3Config{Endpoint: "https://s3.example", Region: "r", Bucket: "bucket-one", CAPEM: "not a certificate"}},
		"a directory and a bucket": {Name: "x", Kind: "s3", Directory: "/x", S3: &storeopen.S3Config{Endpoint: "https://s3.example", Region: "r", Bucket: "bucket-one"}},
		"a bucket for a directory": {Name: "x", Kind: "directory", Directory: "/x", S3: &storeopen.S3Config{Endpoint: "https://s3.example", Region: "r", Bucket: "bucket-one"}},
		"public-key with no key":   {Name: "x", Kind: "s3", Encryption: "public-key", S3: &storeopen.S3Config{Endpoint: "https://s3.example", Region: "r", Bucket: "bucket-one"}},
		"a key with no mode":       {Name: "x", Kind: "s3", PublicKey: "kingres-public-key-v1:AAAAA", S3: &storeopen.S3Config{Endpoint: "https://s3.example", Region: "r", Bucket: "bucket-one"}},
	} {
		// one mistake is a *ValidationError, several (a bucket for a directory is the mistake of the kind and of the settings) are a *ValidationErrors
		var ve *service.ValidationError
		var vs *service.ValidationErrors
		if _, err := s.CreateRepository(ctx, req, "t"); !errors.As(err, &ve) && !errors.As(err, &vs) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a plain http endpoint is refused at the creation, loopback or not, and the acknowledgement of the old contract is no member of the request (review M1 of 2026-12-08)
	for _, ep := range []string{"http://10.20.30.40:9000/", "http://127.0.0.1:9000", "http://localhost:9000"} {
		_, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "lab", Kind: "s3", S3: &storeopen.S3Config{Endpoint: ep, Region: "r", Bucket: "bucket-one"}}, "t")
		var ve *service.ValidationError
		if !errors.As(err, &ve) || ve.Field != "s3/endpoint" {
			t.Errorf("%s: %v", ep, err)
		}
	}
}

// A shared-key repository: the cluster makes the key, the answer carries the sheet once, the key is sealed on this server, the canary is in the repository sealed with it, and
// the check of the sheet opens the canary with the key as typed (and with an archive object when there is one) and finds a wrong key, a key of another repository and a typo.
func TestASharedKeyRepositoryGivesItsSheetOnceAndTheCheckOpensItsCanary(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := withTasks(s)
	dir := filepath.Join(dataDir, "enc")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "enc", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true, Encryption: "shared-key"}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	sheet := r["recoverySheet"].(map[string]any)
	key, err := crypt.DecodeKey(crypt.KindShared, sheet["key"].(string))
	if err != nil || sheet["clusterId"] != "cluster-test" || sheet["repositoryId"] != id || sheet["repository"] != "enc" || r["encryption"] != "shared-key" {
		t.Fatalf("%v %v", sheet, err)
	}
	c, gen, err := heldKey(t, s, dataDir, id, "shared-key")
	if err != nil || gen != 1 || !bytes.Equal(c.SharedKey, key) {
		t.Fatalf("what this server holds: %d %v", gen, err)
	}
	// the other server gets the key by the task that was started
	if len(rec.got) != 1 || rec.got[0].kind != jobs.KindCredentials || rec.got[0].input.(jobs.CredentialsInput).Generation != 1 {
		t.Fatalf("%+v", rec.got)
	}
	// the sheet is shown once: neither a read of the repository nor the catalogue has the key
	again, _ := s.Repository(ctx, id)
	b, _ := json.Marshal(again)
	if _, ok := again["recoverySheet"]; ok || strings.Contains(string(b), sheet["key"].(string)) || strings.Contains(rowText(t, sys), hex.EncodeToString(key)) {
		t.Fatalf("the key is shown again: %s", b)
	}
	// the identity file is the one object in the clear; the canary is sealed
	canary, err := os.ReadFile(filepath.Join(dir, repo.CanaryKey))
	if err != nil || bytes.Contains(canary, []byte("kingres-key-canary")) {
		t.Fatalf("the canary is missing or in the clear: %v", err)
	}
	if _, err := os.ReadFile(filepath.Join(dir, repo.IdentityKey)); err != nil {
		t.Fatal(err)
	}

	// an archive object that the repository holds, sealed the way the archive of a lineage is
	eng := engine.Repository{ID: id, Name: "enc", Kind: "directory", Directory: dir, Base: dataDir, Encryption: "shared-key", ClusterID: "cluster-test", AcknowledgePlainDirectory: true, Refs: refsOf(t, s, id)}
	st, err := s.Engine.Store(eng)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(ctx, "archive/0-7714/00000001/000000010000000000000001", strings.NewReader("a segment"), repo.PutOptions{}); err != nil {
		t.Fatal(err)
	}

	res, err := s.CheckKey(ctx, id, sheet["key"].(string))
	if err != nil {
		t.Fatal(err)
	}
	opened := res["opened"].([]string)
	if res["ok"] != true || len(opened) != 2 || opened[0] != "canary" || !strings.HasPrefix(opened[1], "archive/") || res["keySheetCheckedAt"] == "" {
		t.Fatalf("%v", res)
	}
	if row, _ := s.Repository(ctx, id); row["keySheetCheckedAt"] == nil {
		t.Fatalf("the check was not recorded: %v", row)
	}
	// the text as it is copied by hand
	label, body, _ := strings.Cut(sheet["key"].(string), ":")
	if _, err := s.CheckKey(ctx, id, strings.ToLower(label)+": "+strings.ToLower(strings.ReplaceAll(body, "-", " "))); err != nil {
		t.Fatalf("the key as it is copied by hand: %v", err)
	}

	// a key of another repository, a typo, and the wrong kind of key
	other, _ := crypt.NewSharedKey()
	if _, err := s.CheckKey(ctx, id, crypt.EncodeKey(crypt.KindShared, other)); !errors.Is(err, service.ErrKeyCheckFailed) {
		t.Errorf("another key: %v", err)
	}
	bad := sheet["key"].(string)
	flip := map[byte]byte{'A': 'B', 'B': 'C', 'C': 'D', 'D': 'E', 'E': 'F', 'F': 'G', 'G': 'H', 'H': 'A'}
	i := strings.IndexAny(bad[len(crypt.KindShared)+1:], "ABCDEFGH") + len(crypt.KindShared) + 1
	bad = bad[:i] + string(flip[bad[i]]) + bad[i+1:]
	var ve *service.ValidationError
	_, err = s.CheckKey(ctx, id, bad)
	if !errors.As(err, &ve) || strings.Contains(err.Error(), bad[len(crypt.KindShared)+1:]) {
		t.Errorf("a typo: %v", err)
	}
	priv, _, _ := crypt.KeyPairText()
	if _, err := s.CheckKey(ctx, id, priv); !errors.As(err, &ve) {
		t.Errorf("a private key for a shared-key repository: %v", err)
	}
	if _, err := s.CheckKey(ctx, 99, "x"); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("%v", err)
	}
	plainDir := filepath.Join(dataDir, "plain")
	if err := os.MkdirAll(plainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	plain, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "plain", Kind: "directory", Directory: plainDir, AcknowledgePlainDirectory: true}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckKey(ctx, plain["id"].(int64), "x"); !errors.As(err, &ve) {
		t.Errorf("a repository with no key: %v", err)
	}
}

// A public-key repository: the administrator's public key is all a server holds, there is no sheet, and the check needs the private key.
func TestAPublicKeyRepositoryHoldsOnlyThePublicKeyAndTheCheckNeedsThePrivateOne(t *testing.T) {
	s, _, dataDir := newService(t)
	ctx := context.Background()
	withTasks(s)
	priv, pub, err := crypt.KeyPairText()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "pk")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "pk", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true, Encryption: "public-key", PublicKey: pub}, "t")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	if _, ok := r["recoverySheet"]; ok || r["encryption"] != "public-key" {
		t.Fatalf("%v", r)
	}
	c, _, err := heldKey(t, s, dataDir, id, "public-key")
	if err != nil || len(c.PublicKey) != 32 || len(c.SharedKey) != 0 {
		t.Fatalf("a server must hold the public key and no private or shared key: %v", err)
	}
	if res, err := s.CheckKey(ctx, id, priv); err != nil || res["ok"] != true {
		t.Fatalf("%v %v", res, err)
	}
	other, _, _ := crypt.KeyPairText()
	if _, err := s.CheckKey(ctx, id, other); !errors.Is(err, service.ErrKeyCheckFailed) {
		t.Errorf("another private key: %v", err)
	}
	var ve *service.ValidationError
	if _, err := s.CheckKey(ctx, id, pub); !errors.As(err, &ve) {
		t.Errorf("the public key is not the key that opens: %v", err)
	}
	if _, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "pk2", Kind: "directory", Directory: filepath.Join(dataDir, "pk2"), Encryption: "public-key", PublicKey: priv}, "t"); !isInvalid(err) {
		t.Errorf("a private key given as the public key: %v", err)
	}
}

// An encrypted bucket keeps the key and the access keys as two secrets of the store: the key made at the creation is there when the access keys come, the canary and the identity file are written
// with them, and the check of the sheet reads the bucket. A server that does not hold the key cannot build the next generation on it.
func TestAnEncryptedBucketKeepsItsKeyAndItsAccessKeysAsTwoSecrets(t *testing.T) {
	s, _, dataDir := newService(t)
	ctx := context.Background()
	withTasks(s)
	fake := s3fake.NewTLS(t)
	r, err := s.CreateRepository(ctx, s3Request(fake, "sealed", "shared-key"), "t")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	sheet := r["recoverySheet"].(map[string]any)["key"].(string)
	if fake.Has(repo.IdentityKey) || fake.Has(repo.CanaryKey) {
		t.Fatal("the bucket was written to before there were access keys")
	}
	if _, err := s.SetCredentials(ctx, id, service.CredentialsRequest{AccessKeyID: fake.Access, SecretAccessKey: fake.Secret}, "t"); err != nil {
		t.Fatal(err)
	}
	if !fake.Has(repo.IdentityKey) || !fake.Has(repo.CanaryKey) {
		t.Fatalf("%v", fake.Keys())
	}
	kc, kgen, kerr := heldKey(t, s, dataDir, id, "shared-key")
	key, _ := crypt.DecodeKey(crypt.KindShared, sheet)
	if kerr != nil || kgen != 1 || !bytes.Equal(kc.SharedKey, key) {
		t.Fatalf("the key after the access keys: gen %d %v", kgen, kerr)
	}
	if ac, agen, aerr := heldS3(t, s, dataDir, id, fake); aerr != nil || agen != 1 || ac.SecretAccessKey != fake.Secret || len(ac.SharedKey) != 0 {
		t.Fatalf("the access keys: gen %d %v", agen, aerr)
	}
	if bytes.Contains(fake.Bytes(repo.CanaryKey), []byte("kingres-key-canary")) {
		t.Fatal("the canary is in the clear in the bucket")
	}
	if res, err := s.CheckKey(ctx, id, sheet); err != nil || res["ok"] != true {
		t.Fatalf("%v %v", res, err)
	}
	other, _ := crypt.NewSharedKey()
	if _, err := s.CheckKey(ctx, id, crypt.EncodeKey(crypt.KindShared, other)); !errors.Is(err, service.ErrKeyCheckFailed) {
		t.Errorf("%v", err)
	}
	// a server that lost its file cannot make the next generation: the key would be lost with it
	if err := os.Remove(filepath.Join(archive.SecretsDir(dataDir), refsOf(t, s, id).Key+".active.sealed")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetCredentials(ctx, id, service.CredentialsRequest{AccessKeyID: fake.Access, SecretAccessKey: fake.Secret}, "t"); !errors.Is(err, service.ErrCredentialsMissing) {
		t.Errorf("%v", err)
	}
}

// H4 of the review: keys that the store refuses are found before anything is sealed or counted, so that a wrong key never replaces the keys that work (every server archives
// with the sealed file).
func TestWrongKeysDoNotReplaceTheKeysThatWork(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := withTasks(s)
	fake := s3fake.NewTLS(t)
	r, err := s.CreateRepository(ctx, s3Request(fake, "offsite", ""), "tester")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	if _, err := s.SetCredentials(ctx, id, service.CredentialsRequest{AccessKeyID: fake.Access, SecretAccessKey: fake.Secret}, "tester"); err != nil {
		t.Fatal(err)
	}
	tasks := len(rec.got)
	var before int64
	if err := sys.QueryRow(ctx, `SELECT cred_generation FROM kingres_cp.backup_repository WHERE id = $1`, id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	wrong := throwaway(t, "wrong-secret")
	if _, err := s.SetCredentials(ctx, id, service.CredentialsRequest{AccessKeyID: fake.Access, SecretAccessKey: wrong}, "tester"); !errors.Is(err, service.ErrUnreachable) {
		t.Fatalf("wrong keys: %v", err)
	}
	c, gen, err := heldS3(t, s, dataDir, id, fake)
	if err != nil || gen != before || c.SecretAccessKey != fake.Secret {
		t.Fatalf("the keys that work were replaced: generation %d (was %d), %v", gen, before, err)
	}
	var after int64
	if err := sys.QueryRow(ctx, `SELECT cred_generation FROM kingres_cp.backup_repository WHERE id = $1`, id).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before || len(rec.got) != tasks {
		t.Fatalf("a refused key was counted or sent: generation %d (was %d), tasks %d (was %d)", after, before, len(rec.got), tasks)
	}
}

// M7 of the review: no server holds the private key of a repository that is encrypted to a public key and this release has no way to give it to a task, so the operations that
// read the backups are refused at once (409 credentials_missing) and the repository says so in its warnings.
func TestAPublicKeyRepositoryRefusesTheOperationsThatReadItsBackups(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	rec := withTasks(s)
	if err := catalog.SetEnabled(ctx, sys, true); err != nil {
		t.Fatal(err)
	}
	_, pub, err := crypt.KeyPairText()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(dataDir, "pk")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "pk", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true, Encryption: "public-key", PublicKey: pub}, "t")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	if w, _ := r["warnings"].([]string); len(w) == 0 || !strings.Contains(w[len(w)-1], "public key") {
		t.Fatalf("the answer of the creation does not say what the repository cannot do: %v", r["warnings"])
	}
	if _, err := sys.Exec(ctx, `UPDATE kingres_cp.backup_repository SET state = 'ready', cluster_default = true`); err != nil {
		t.Fatal(err)
	}
	before := len(rec.got) // the creation sent the public key to the servers
	if _, _, err := s.ExpireBackups(ctx, id, true, "t"); !errors.Is(err, service.ErrCredentialsMissing) {
		t.Errorf("the plan of an expiry: %v", err)
	}
	if _, _, err := s.ExpireBackups(ctx, id, false, "t"); !errors.Is(err, service.ErrCredentialsMissing) || len(rec.got) != before {
		t.Errorf("an expiry: %v (tasks %d)", err, len(rec.got))
	}
	g := 1 // the map group (0) is refused before the repository is read: its restore is a part of the restore of a cluster
	if _, err := s.PlanRestore(ctx, restoreplan.Request{Kind: restoreplan.KindInstance, GroupID: &g, Target: restoreplan.Target{Type: restoreplan.TargetLatest}}); !errors.Is(err, service.ErrCredentialsMissing) {
		t.Errorf("the plan of a restore: %v", err)
	}
	// an incremental run reads the manifest of the backup before it; the schedules skip with a reason instead of failing at every time
	n := len(rec.got)
	if _, err := s.StartRun(ctx, service.RunRequest{Kind: "incremental", RepositoryID: &id}, "t"); !errors.Is(err, service.ErrCredentialsMissing) || len(rec.got) != n {
		t.Errorf("an incremental run: %v", err)
	}
	var skip *schedule.Skip
	if _, err := (service.ScheduleStarter{S: s}).StartExpire(ctx, id, "t"); !errors.As(err, &skip) {
		t.Errorf("a scheduled expiry: %v", err)
	}
	if _, err := (service.ScheduleStarter{S: s}).StartRun(ctx, "incremental", id, 1, false, "t"); !errors.As(err, &skip) {
		t.Errorf("a scheduled incremental run: %v", err)
	}
	if got, err := s.Repository(ctx, id); err != nil {
		t.Error(err)
	} else if w, _ := got["warnings"].([]string); len(w) == 0 {
		t.Errorf("the repository does not say it: %v", got["warnings"])
	}
}

type brokenTopo struct{ topo }

func (brokenTopo) Servers(context.Context) ([]string, error) {
	return nil, errors.New("the catalogue of servers cannot be read")
}

// N4 of the re-review: when a step after the activation fails, the catalogue is not changed half way: the count, the author and the holders are
// written in one transaction.
func TestWhenAStepAfterTheActivationFailsTheCatalogueIsNotChangedHalfWay(t *testing.T) {
	s, sys, dataDir := newService(t)
	ctx := context.Background()
	withTasks(s)
	s.ServerID = "a"
	fake := s3fake.NewTLS(t)
	r, err := s.CreateRepository(ctx, s3Request(fake, "offsite", ""), "tester")
	if err != nil {
		t.Fatal(err)
	}
	id := r["id"].(int64)
	if _, err := s.SetCredentials(ctx, id, service.CredentialsRequest{AccessKeyID: fake.Access, SecretAccessKey: fake.Secret}, "tester"); err != nil {
		t.Fatal(err)
	}
	s.Topology = brokenTopo{topo{0: "a"}}
	if _, err := s.SetCredentials(ctx, id, service.CredentialsRequest{AccessKeyID: fake.Access, SecretAccessKey: fake.Secret}, "second"); err == nil {
		t.Fatal("a step that failed was reported as done")
	}
	var by string
	if err := sys.QueryRow(ctx, `SELECT cred_changed_by FROM kingres_cp.backup_repository WHERE id = $1`, id).Scan(&by); err != nil || by != "tester" {
		t.Fatalf("the catalogue shows the keys that were put back as changed by %q: %v", by, err)
	}
	if c, _, err := heldS3(t, s, dataDir, id, fake); err != nil || c.SecretAccessKey != fake.Secret {
		t.Fatalf("the file: %v", err)
	}
}

// refsOf reads the ids of the secrets of a repository from the catalogue.
func refsOf(t *testing.T, s *service.Service, id int64) repocreds.Refs {
	t.Helper()
	var r repocreds.Refs
	err := s.Sys(context.Background(), func(c *pgx.Conn) error {
		return c.QueryRow(context.Background(), `SELECT s3_secret_id, key_secret_id FROM kingres_cp.backup_repository WHERE id = $1`, id).Scan(&r.S3, &r.Key)
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// heldKey opens the key of a repository from the store of this server, with the binding of the repository, and returns it with its generation.
func heldKey(t *testing.T, s *service.Service, dataDir string, id int64, mode string) (repocreds.Credentials, int64, error) {
	t.Helper()
	d, err := repocredstest.New(t, archive.SecretsDir(dataDir)).S.OpenActive(refsOf(t, s, id).Key, secretstore.KindBackupRepoKey, repocreds.KeyBinding(id, mode))
	if err != nil {
		return repocreds.Credentials{}, 0, err
	}
	return repocreds.Credentials{SharedKey: d.Fields[secretstore.FieldSharedKey].Bytes(), PublicKey: d.Fields[secretstore.FieldPublicKey].Bytes()}, d.Gen, nil
}

// heldS3 opens the access keys of a bucket from the store of this server, with the binding of the bucket, and returns them with their generation.
func heldS3(t *testing.T, s *service.Service, dataDir string, id int64, f *s3fake.Fake) (repocreds.Credentials, int64, error) {
	t.Helper()
	b, err := repocreds.S3Binding(repocreds.PlaceOf(f.URL(), f.Region, f.Bucket, true, f.CAPEM()))
	if err != nil {
		t.Fatal(err)
	}
	d, err := repocredstest.New(t, archive.SecretsDir(dataDir)).S.OpenActive(refsOf(t, s, id).S3, secretstore.KindBackupS3, b)
	if err != nil {
		return repocreds.Credentials{}, 0, err
	}
	return repocreds.Credentials{AccessKeyID: d.Fields[secretstore.FieldAccessKeyID].Reveal(), SecretAccessKey: d.Fields[secretstore.FieldSecretAccessKey].Reveal()}, d.Gen, nil
}

// A secret that the store staged for a repository that could not be made is removed with the row (review LOW 5 of 2026-12-08): it has no owner, and the store would keep it and
// send it again at every reconcile.
type rotateThenFail struct{ service.Secrets }

func (r rotateThenFail) Rotate(ctx context.Context, req credsvc.StageRequest, check credsvc.CheckFunc) (credsvc.Record, error) {
	rec, err := r.Secrets.Rotate(ctx, req, check)
	if err != nil {
		return rec, err
	}
	return rec, errors.New("a server went away after the activation")
}

func TestTheKeyOfARepositoryThatCouldNotBeMadeIsRemovedFromTheStore(t *testing.T) {
	s, _, dataDir := newService(t)
	ctx := context.Background()
	dir := filepath.Join(dataDir, "enc")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sealed := func() []string {
		var out []string
		es, _ := os.ReadDir(archive.SecretsDir(dataDir))
		for _, e := range es {
			if strings.HasSuffix(e.Name(), ".sealed") {
				out = append(out, e.Name())
			}
		}
		return out
	}
	s.Creds = rotateThenFail{s.Creds}
	if _, err := s.CreateRepository(ctx, service.CreateRepositoryRequest{Name: "enc", Kind: "directory", Directory: dir, AcknowledgePlainDirectory: true, Encryption: "shared-key"}, "tester"); err == nil {
		t.Fatal("the creation went on after the key could not be put")
	}
	if left := sealed(); len(left) != 0 {
		t.Fatalf("the key of a repository that does not exist is still sealed on this server: %v", left)
	}
	if rs, err := s.Repositories(ctx, 10, ""); err != nil || len(rs.Items) != 0 {
		t.Fatalf("%v %v", rs.Items, err)
	}
}

// isInvalid is true for a refusal of the request: one mistake is a *ValidationError, several are a *ValidationErrors.
func isInvalid(err error) bool {
	var one *service.ValidationError
	var many *service.ValidationErrors
	return errors.As(err, &one) || errors.As(err, &many)
}
