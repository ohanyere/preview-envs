// Command manager runs the preview controller or lists orphan namespaces.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	api "github.com/ohanyere/preview-envs/api/v1alpha1"
	"github.com/ohanyere/preview-envs/internal/controller"
	"github.com/ohanyere/preview-envs/internal/reaper"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	control "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	server "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("component", "manager")
	slog.SetDefault(logger)
	ctrl.SetLogger(logr.FromSlogHandler(logger.Handler()))
	if err := run(ctrl.SetupSignalHandler()); err != nil {
		logger.Error("manager stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	domain := os.Getenv("BASE_DOMAIN")
	if domain == "" {
		domain = "localtest.me"
	}
	limit := 5
	if raw := os.Getenv("MAX_ENVS_PER_OWNER"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return errors.New("invalid MAX_ENVS_PER_OWNER")
		}
		limit = n
	}
	flag.StringVar(&domain, "base-domain", domain, "wildcard preview domain")
	flag.IntVar(&limit, "max-envs-per-owner", limit, "positive owner limit")
	flag.Parse()
	if limit < 1 || len(validation.IsDNS1123Subdomain(strings.Repeat("x", 63)+"."+domain)) != 0 {
		return errors.New("invalid domain or owner limit")
	}
	if flag.NArg() > 1 || flag.NArg() == 1 && flag.Arg(0) != "audit" {
		return errors.New("usage: manager [flags] [audit]")
	}
	s := runtime.NewScheme()
	if err := scheme.AddToScheme(s); err != nil {
		return err
	}
	api.Register(s)
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	cfg.Timeout = 30 * time.Second
	cfg.QPS = 60
	cfg.Burst = 100
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		return err
	}
	if flag.Arg(0) == "audit" {
		names, err := reaper.Audit(ctx, c)
		if err != nil {
			return err
		}
		for _, name := range names {
			fmt.Println(name)
		}
		if len(names) > 0 {
			return fmt.Errorf("%d orphan namespaces", len(names))
		}
		fmt.Println("0 orphan namespaces")
		return nil
	}
	grace := 15 * time.Second
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: s, LeaderElection: true, LeaderElectionNamespace: "preview-system", LeaderElectionID: "preview-envs.platform.ohanyere.cv", GracefulShutdownTimeout: &grace, Metrics: server.Options{BindAddress: "0"}, HealthProbeBindAddress: "0"})
	if err != nil {
		return err
	}
	r := &controller.Reconciler{Client: c, Domain: domain, Limit: limit, Now: time.Now, Recorder: mgr.GetEventRecorder("preview-envs")}
	if err := r.Metrics(metrics.Registry); err != nil {
		return err
	}
	if err := ctrl.NewControllerManagedBy(mgr).For(&api.PreviewEnvironment{}).WithOptions(control.Options{MaxConcurrentReconciles: 1}).Complete(r); err != nil {
		return err
	}
	var ready atomic.Bool
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(metrics.Registry, promhttp.HandlerOpts{}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	srv := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-ctx.Done():
		case <-mgr.Elected():
			ready.Store(mgr.GetCache().WaitForCacheSync(ctx))
		}
	}()
	stopped := make(chan error, 1)
	go func() {
		err := srv.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		stopped <- err
		cancel()
	}()
	err = mgr.Start(ctx)
	ready.Store(false)
	drain, stop := context.WithTimeout(context.Background(), grace)
	defer stop()
	return errors.Join(err, srv.Shutdown(drain), <-stopped)
}
