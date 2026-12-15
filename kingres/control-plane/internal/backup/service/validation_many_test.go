// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/settings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/storeopen"
)

func fieldsOf(t *testing.T, err error) []string {
	t.Helper()
	items, ok := asValidation(err)
	if !ok {
		t.Fatalf("not a validation error: %v", err)
	}
	var out []string
	for _, it := range items {
		out = append(out, it.Field)
	}
	return out
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := map[string]int{}
	for _, x := range a {
		m[x]++
	}
	for _, x := range b {
		m[x]--
	}
	for _, n := range m {
		if n != 0 {
			return false
		}
	}
	return true
}

// A bucket with several wrong fields is refused with a message for each, not with the first.
func TestCheckS3NamesEveryWrongField(t *testing.T) {
	_, bad := checkS3All(&storeopen.S3Config{Endpoint: "http://s3.example", Region: "eu west", Bucket: "X", Prefix: "/a//b"})
	var got []string
	for _, b := range bad {
		got = append(got, b.Field)
	}
	if want := []string{"s3/endpoint", "s3/region", "s3/bucket", "s3/prefix"}; !sameSet(got, want) {
		t.Errorf("fields %v, want %v", got, want)
	}
	if _, bad := checkS3All(&storeopen.S3Config{Endpoint: "https://s3.example", Region: "eu-west-1", Bucket: "my-bucket"}); len(bad) != 0 {
		t.Errorf("a good bucket: %v", bad)
	}
	// the single-error form is the first mistake, as before
	if _, err := checkS3(&storeopen.S3Config{Endpoint: "http://s3.example", Region: "eu west", Bucket: "X"}); err == nil || fieldsOf(t, err)[0] != "s3/endpoint" {
		t.Errorf("checkS3: %v", err)
	}
	if validationOf(nil) != nil {
		t.Error("no mistake is no error")
	}
	if _, isMany := validationOf([]*ValidationError{{"a", "x"}}).(*ValidationErrors); isMany {
		t.Error("one mistake is the ValidationError itself")
	}
}

// Every refused setting of a document is a mistake of its own, named by the setting.
func TestRefusedSettingsAreNamedOneByOne(t *testing.T) {
	d := settings.Defaults()
	d.Archive.PushParallelism = 99
	d.Archive.CompressionLevel = 0
	d.Restore.ScratchPerServer = 99
	err := settingsValidation(d.Validate())
	got := fieldsOf(t, err)
	for _, want := range []string{"archive.pushParallelism", "archive.compressionLevel", "restore.scratchPerServer"} {
		found := false
		for _, g := range got {
			found = found || g == want
		}
		if !found {
			t.Errorf("%s is not named in %v", want, got)
		}
	}
	if len(got) < 3 {
		t.Errorf("fields %v", got)
	}
	if e := settingsValidation(nil); e != nil {
		t.Errorf("nil: %v", e)
	}
}
