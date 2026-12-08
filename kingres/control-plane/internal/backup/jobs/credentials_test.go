// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/native"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repocreds/repocredstest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/s3store/s3fake"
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

// A server that holds no keys of a bucket does not show up as a server that cannot reach it: the probe says credentialsMissing, and once the keys are there the same probe
// reaches the bucket (the fake of the test verifies the signature of every request).
func TestAProbeOfABucketSaysWhenTheServerHoldsNoKeys(t *testing.T) {
	fake := s3fake.NewTLS(t)
	dir := t.TempDir()
	store := repocredstest.New(t, dir)
	eng := native.New(native.Options{DataDir: dir, Creds: store.Source()})
	w := &Worker{Self: "a", Engine: eng, Instances: fakeInstances{}, DataDir: dir}
	s3 := &storeopen.S3Config{Endpoint: fake.URL(), Region: fake.Region, Bucket: fake.Bucket, PathStyle: true, CAPEM: fake.CAPEM()}
	spec := RepoSpec{ID: 4, Name: "bucket", Kind: "s3", ClusterID: "c1", Encryption: engine.EncryptionNone, S3: s3, Refs: repocreds.Refs{S3: "s-probe4"}}
	res, err := w.Probe(context.Background(), ProbeRequest{Repo: spec})
	if err != nil || res.OK || len(res.Steps) != 1 || res.Steps[0].Name != "credentials" || !strings.Contains(res.Steps[0].Error, "credentialsMissing") {
		t.Fatalf("a server with no keys: %+v %v", res, err)
	}
	store.InstallS3(t, "s-probe4", 1, repocreds.PlaceOf(s3.Endpoint, s3.Region, s3.Bucket, s3.PathStyle, s3.CAPEM), repocreds.Credentials{AccessKeyID: fake.Access, SecretAccessKey: fake.Secret})
	res, err = w.Probe(context.Background(), ProbeRequest{Repo: spec})
	if err != nil || !res.OK {
		t.Fatalf("with the keys: %+v %v", res, err)
	}
	if fake.AuthFailures() != 0 {
		t.Fatalf("%d requests were signed with keys that the store did not accept", fake.AuthFailures())
	}
	// the keys are bound to the place: the same file does not open for another bucket
	other := spec
	o := *s3
	o.Bucket = "another-bucket"
	other.S3 = &o
	if res, err = w.Probe(context.Background(), ProbeRequest{Repo: other}); err == nil && res.OK {
		t.Fatal("the keys of one bucket were used for another")
	}
}
