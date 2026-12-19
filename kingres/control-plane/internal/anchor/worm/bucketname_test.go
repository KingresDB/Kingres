// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package worm

import (
	"strings"
	"testing"
)

// A bucket name follows the rule of S3: 3 to 63 of lower case letters, digits, dots and hyphens, beginning and ending with a letter or a digit.
func TestBucketNameFollowsTheRuleOfS3(t *testing.T) {
	for _, b := range []string{"abc", "my-bucket", "a.b-c1", "123", strings.Repeat("a", 63)} {
		if _, err := (Config{Region: "r1", Bucket: b}).Normalize(); err != nil {
			t.Errorf("%q must be accepted: %v", b, err)
		}
	}
	for _, b := range []string{"", "ab", "My-Bucket", "my_bucket", "-abc", "abc-", ".abc", "abc.", "a..b", "a/b", strings.Repeat("a", 64)} {
		if _, err := (Config{Region: "r1", Bucket: b}).Normalize(); err == nil {
			t.Errorf("%q must be refused", b)
		}
	}
}
