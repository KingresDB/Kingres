// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/catalog"
)

// The archive status opens the repository of a lineage with its S3 part and the references of its secrets (issue 74).
func TestLineageOfKeepsTheS3PartOfTheRepository(t *testing.T) {
	s := &Service{DataDir: "/var/lib/kingresd", ClusterID: func() string { return "c1" }}
	three, four := "sec-3", "key-4"
	r := catalog.Repository{ID: 7, Name: "s3repo", Kind: "s3", S3SecretID: three, KeySecretID: four,
		Config: []byte(`{"s3":{"endpoint":"https://minio:9000","region":"us-east-1","bucket":"b","prefix":"p","pathStyle":true,"caPem":"PEM"}}`)}
	lin, err := s.lineageOf(r, catalog.Lineage{ID: 1, GroupID: 2, SystemIdentifier: "99"})
	if err != nil {
		t.Fatal(err)
	}
	got := lin.Repository.S3
	if got == nil || got.Endpoint != "https://minio:9000" || got.Region != "us-east-1" || got.Bucket != "b" || got.Prefix != "p" || !got.PathStyle || got.CAPEM != "PEM" {
		t.Fatalf("the S3 part was lost: %+v", got)
	}
	if lin.Repository.Kind != "s3" || lin.GroupID != 2 || lin.SystemIdentifier != "99" || lin.Repository.Refs.S3 != "sec-3" {
		t.Fatalf("%+v", lin)
	}
	// a directory repository keeps its directory and its base
	d := catalog.Repository{ID: 8, Kind: "directory", Config: []byte(`{"directory":"/var/lib/kingresd/repo"}`)}
	lin, err = s.lineageOf(d, catalog.Lineage{GroupID: 1})
	if err != nil || lin.Repository.Directory != "/var/lib/kingresd/repo" || lin.Repository.Base == "" {
		t.Fatalf("%+v %v", lin, err)
	}
}
