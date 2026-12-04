// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/githubrel"
)

// upgradeGitHub is the client of the releases. In the build of the cluster tests (the tag kingres_testhooks, which a release is never built with) the environment can point it at
// a test server: KINGRES_TEST_GITHUB_API is the address of the API (https, a loopback address) and KINGRES_TEST_GITHUB_CA the file of the certificate authority of that server;
// the one host that the address names is then the only host that is allowed, over TLS that is checked against that authority. Without them it is the client of production.
func upgradeGitHub() *githubrel.Client {
	api, ca := os.Getenv("KINGRES_TEST_GITHUB_API"), os.Getenv("KINGRES_TEST_GITHUB_CA")
	if api == "" || ca == "" {
		return githubrel.New()
	}
	u, err := url.Parse(api)
	pem, rerr := os.ReadFile(ca)
	pool := x509.NewCertPool()
	if err != nil || u.Hostname() == "" || rerr != nil || !pool.AppendCertsFromPEM(pem) {
		return githubrel.New()
	}
	return &githubrel.Client{API: api, Hosts: []string{u.Hostname()}, IdleTimeout: 30 * time.Second,
		HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}}
}
