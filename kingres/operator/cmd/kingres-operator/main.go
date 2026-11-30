// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-operator has two modes (design 16.1): "manager", the
// controller that runs as a Deployment, and "form", the one shot of the chart's
// formation Job. In this increment "manager" runs the reconcile skeleton and
// "form" is not built yet: it exits with an error, so that the chart's Job fails
// loudly instead of pretending to form a cluster.
package main

import (
	"flag"
	"fmt"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/controller"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: kingres-operator manager|form [flags]")
		os.Exit(2)
	}
	mode, args := os.Args[1], os.Args[2:]
	switch mode {
	case "manager":
		os.Exit(runManager(args))
	case "form":
		fmt.Fprintln(os.Stderr, "kingres-operator form: the formation procedure is not built in this version of the operator")
		os.Exit(3)
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q\n", mode)
		os.Exit(2)
	}
}

func runManager(args []string) int {
	fs := flag.NewFlagSet("manager", flag.ExitOnError)
	metricsAddr := fs.String("metrics-bind-address", ":8080", "address of the metrics endpoint")
	probeAddr := fs.String("health-probe-bind-address", ":8081", "address of /healthz and /readyz")
	leaderElect := fs.Bool("leader-elect", true, "elect a leader so that two replicas never work at once (16.3)")
	namespace := fs.String("leader-election-namespace", "", "namespace of the leader election Lease")
	_ = fs.Parse(args)

	// No resource of the cluster's own logs a secret (Th16): the logger is the
	// library's JSON logger with the fields the code gives it and no request dumps.
	ctrl.SetLogger(zap.New(zap.UseDevMode(false)))
	setup := ctrl.Log.WithName("setup")

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		setup.Error(err, "scheme")
		return 1
	}
	if err := v1.AddToScheme(scheme); err != nil {
		setup.Error(err, "scheme")
		return 1
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                  scheme,
		Metrics:                 metricsserver.Options{BindAddress: *metricsAddr},
		HealthProbeBindAddress:  *probeAddr,
		LeaderElection:          *leaderElect,
		LeaderElectionID:        "kingres-operator.db.kingresdb.com",
		LeaderElectionNamespace: *namespace,
	})
	if err != nil {
		setup.Error(err, "manager")
		return 1
	}
	r := &controller.Reconciler{Client: mgr.GetClient(), Scheme: scheme, Upgrade: upgrade.Unsupported{}}
	if err := r.SetupWithManager(mgr); err != nil {
		setup.Error(err, "controller")
		return 1
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setup.Error(err, "healthz")
		return 1
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setup.Error(err, "readyz")
		return 1
	}
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setup.Error(err, "manager stopped")
		return 1
	}
	return 0
}
