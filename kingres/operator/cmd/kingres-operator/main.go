// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-operator has two modes (design 16.1): "manager", the
// controller that runs as a Deployment, and "form", the one shot of the chart's
// formation Job. In this increment "manager" runs the reconcile skeleton and
// "form" runs the formation of design 13.1 (the chart's Job)
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/controller"
	"github.com/KingresDB/Kingres/kingres/operator/internal/upgrade"
)

// version is set by the build (-X main.version=...).
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: kingres-operator manager|form|version [flags]")
		os.Exit(2)
	}
	mode, args := os.Args[1], os.Args[2:]
	switch mode {
	case "manager":
		os.Exit(runManager(args))
	case "version":
		fmt.Println(version)
	case "form":
		os.Exit(runForm(args, os.Stderr))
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
	opNS := fs.String("operator-namespace", os.Getenv("POD_NAMESPACE"), "the namespace of the operator's own pods: the network policy of a cluster admits them from there")
	watch := fs.String("watch-namespaces", "", "comma-separated namespaces to watch (default: all the operator may see; the chart sets them)")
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
	cacheOpts := cache.Options{}
	if *watch != "" {
		cacheOpts.DefaultNamespaces = map[string]cache.Config{}
		for _, ns := range strings.Split(*watch, ",") {
			if ns = strings.TrimSpace(ns); ns != "" {
				cacheOpts.DefaultNamespaces[ns] = cache.Config{}
			}
		}
	}
	restCfg := ctrl.GetConfigOrDie()
	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		// The operator has no list or watch on Secrets (design 16.7), nor on Ingresses unless
		// the chart is told so: they are read by
		// name, straight from the API server, and never through the cache (controller.UncachedKinds).
		Client:                  client.Options{Cache: &client.CacheOptions{DisableFor: controller.UncachedKinds()}},
		Cache:                   cacheOpts,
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
	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		setup.Error(err, "clientset")
		return 1
	}
	// The log of a pod carries the pin of a joining server (13.1 step 5).
	logs := func(ctx context.Context, ns, pod string) (string, error) {
		limit := int64(2 << 20)
		b, err := cs.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{Container: "kingresd", LimitBytes: &limit}).DoRaw(ctx)
		return string(b), err
	}
	r := &controller.Reconciler{Client: mgr.GetClient(), Scheme: scheme, Upgrade: upgrade.Unsupported{},
		Connect: controller.NewConnector(mgr.GetClient(), mgr.GetAPIReader(), logs),
		Reader:  mgr.GetAPIReader(), Recorder: mgr.GetEventRecorderFor("kingres-operator"), OperatorNamespace: *opNS}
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
