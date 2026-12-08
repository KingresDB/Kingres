// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-witness is a witness of the multi-node ledger (C2SP tlog-witness): it keeps the latest checkpoint it cosigned for each
// log it follows, cosigns a new checkpoint only when it extends that one, and refuses a rollback or a fork.
//
//	kingres-witness run -config FILE
//	kingres-witness keygen -name NAME -out KEYFILE
//	kingres-witness version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
	"github.com/KingresDB/Kingres/kingres/witness/internal/config"
	"github.com/KingresDB/Kingres/kingres/witness/internal/keyfile"
	"github.com/KingresDB/Kingres/kingres/witness/internal/server"
	"github.com/KingresDB/Kingres/kingres/witness/internal/store"
)

// version is set by the linker (-X main.version=...).
var version = "dev"

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errw, "usage: kingres-witness run -config FILE | keygen -name NAME -out KEYFILE | version")
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(out, "kingres-witness", version)
		return 0
	case "keygen":
		fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
		fs.SetOutput(errw)
		name := fs.String("name", "", "the cosigner name of the witness")
		path := fs.String("out", "", "the key file to create (it must not exist)")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		if !witness.ValidName(*name) || *path == "" {
			fmt.Fprintln(errw, "keygen needs -name (a valid cosigner name) and -out")
			return 2
		}
		pub, err := keyfile.Generate(*path)
		if err != nil {
			fmt.Fprintln(errw, "keygen:", err)
			return 1
		}
		c, err := witness.NewCosigner(*name, pub)
		if err != nil {
			fmt.Fprintln(errw, "keygen:", err)
			return 1
		}
		fmt.Fprintln(out, c.VKey())
		return 0
	case "run":
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		fs.SetOutput(errw)
		cfgPath := fs.String("config", "", "the configuration file")
		if fs.Parse(args[1:]) != nil || *cfgPath == "" {
			fmt.Fprintln(errw, "run needs -config")
			return 2
		}
		if err := serve(*cfgPath, errw); err != nil {
			fmt.Fprintln(errw, "kingres-witness:", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(errw, "unknown command %q\n", args[0])
	return 2
}

func serve(cfgPath string, errw io.Writer) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	key, err := keyfile.Load(cfg.KeyFile)
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.StateDir, cfg.EvidenceMaxBytes)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewJSONHandler(errw, nil))
	svc, err := server.New(server.Options{Config: cfg, Key: key, Store: st, Log: log})
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.Listen, Handler: svc.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 16 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() {
		log.Info("kingres-witness started", "version", version, "name", cfg.Name, "listen", cfg.Listen, "logs", len(cfg.Logs))
		if cfg.TLSCert != "" {
			errc <- srv.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
		} else {
			errc <- srv.ListenAndServe()
		}
	}()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		log.Info("stopping")
		return srv.Shutdown(sctx)
	}
	return nil
}
