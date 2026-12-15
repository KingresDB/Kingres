// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
)

func TestCheckS3RefusesLinkLocalMulticastAndUnspecifiedEndpoints(t *testing.T) {
	mk := func(ep string) *storeopen.S3Config {
		return &storeopen.S3Config{Endpoint: ep, Region: "eu-1", Bucket: "kingres-backups"}
	}
	for _, ep := range []string{"https://169.254.169.254", "https://[fe80::1]:9000", "https://0.0.0.0", "https://[::]", "https://224.0.0.5"} {
		if _, err := checkS3(mk(ep)); err == nil {
			t.Errorf("%s was accepted", ep)
		}
	}
	for _, ep := range []string{"https://127.0.0.1:9000", "https://10.0.0.7:9000", "https://minio.internal:9000", "https://s3.eu-west-1.amazonaws.com"} {
		if _, err := checkS3(mk(ep)); err != nil {
			t.Errorf("%s: %v", ep, err)
		}
	}
}
