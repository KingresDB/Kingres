// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
	"github.com/KingresDB/Kingres/kingres/operator/internal/kingres"
)

// runForm is the one shot of the chart's Job (design 13.5): it reads the
// formation config, makes the clients and runs the formation. Exit codes: 0 done,
// 1 the formation stopped with a reason (the message says it), 2 usage.
func runForm(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("form", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "/etc/kingres/formation/formation.json", "the formation config (names and facts, no secret)")
	timeout := fs.Duration("timeout", 55*time.Minute, "the whole run (the Job's deadline is longer)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	raw, err := os.ReadFile(*cfgPath)
	if err != nil {
		fmt.Fprintln(stderr, "form:", err)
		return 2
	}
	var cfg formation.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fmt.Fprintln(stderr, "form: the config is not valid:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	kube, err := formation.NewInCluster(cfg)
	if err != nil {
		fmt.Fprintln(stderr, "form:", err)
		return 1
	}
	// A release that switched the console Ingress off: the Ingress that its hook made is not tracked by Helm and
	// would stay published, so it is removed first (nothing else is touched).
	if removed, err := kube.RemoveConsoleIngress(ctx); err != nil {
		fmt.Fprintln(stderr, "form:", err)
		return 1
	} else if len(removed) > 0 {
		fmt.Fprintln(stderr, "form: removed", removed, "(ingress.console.enabled is false)")
	}
	// The CA of the REST certificate is in the Secret of the certificate (ca.crt).
	tlsSecret, err := kube.Secret(ctx, cfg.Secrets.RestTLS)
	if err != nil {
		fmt.Fprintln(stderr, "form: reading the REST certificate Secret:", err)
		return 1
	}
	rest, err := kingres.New(tlsSecret["ca.crt"], cfg.RestPort)
	if err != nil {
		fmt.Fprintln(stderr, "form: the Secret", cfg.Secrets.RestTLS, "has no valid ca.crt:", err)
		return 1
	}
	f := &formation.Former{
		Cfg: cfg, K8s: kube, REST: rest, PollInterval: 5 * time.Second, PollAttempts: 360,
		// The messages hold names and counts, never a value of a Secret.
		Log: func(format string, a ...any) { fmt.Fprintf(stderr, "form: "+format+"\n", a...) },
	}
	if err := f.Run(ctx); err != nil {
		fmt.Fprintln(stderr, "form:", err)
		return 1
	}
	return 0
}
