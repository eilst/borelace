package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	api "github.com/eilst/borelace/api/v1alpha1"
	"github.com/eilst/borelace/internal/operator"
	"github.com/eilst/borelace/internal/relay"
	"github.com/eilst/borelace/internal/tunnel"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	var c operator.Controller
	ns := os.Getenv("POD_NAMESPACE")
	flag.StringVar(&c.Domain, "domain", "", "wildcard DNS suffix")
	flag.BoolVar(&c.AllowPublic, "allow-public", false, "admit anonymous public routes")
	flag.DurationVar(&c.MaxTTL, "max-ttl", 4*time.Hour, "maximum lifetime")
	flag.Parse()
	if ns == "" || !tunnel.ValidDomain(c.Domain) || c.MaxTTL < 30*time.Second || c.MaxTTL > 24*time.Hour {
		return errors.New("invalid namespace, domain or maximum lifetime")
	}

	ctrl.SetLogger(zap.New())
	scheme := runtime.NewScheme()
	api.AddToScheme(scheme)
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme: scheme, Cache: cache.Options{DefaultNamespaces: map[string]cache.Config{ns: {}}},
		Metrics: metrics.Options{BindAddress: "0"}, HealthProbeBindAddress: ":8081",
	})
	if err != nil {
		return err
	}
	router := relay.New()
	c.Client = mgr.GetClient()
	c.Routes = router
	if err := ctrl.NewControllerManagedBy(mgr).For(&api.Tunnel{}).Complete(&c); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("live", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("cache", func(r *http.Request) error {
		if !mgr.GetCache().WaitForCacheSync(r.Context()) {
			return errors.New("cache unavailable")
		}
		return nil
	}); err != nil {
		return err
	}
	srv := http.Server{Addr: ":8080", Handler: router, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 50 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: tunnel.MaxHeaders}
	if err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		go func() { <-ctx.Done(); router.Close(); _ = srv.Close() }()
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}
