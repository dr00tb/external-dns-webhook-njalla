// Command webhook runs the external-dns webhook provider for Njalla.
package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/provider/webhook/api"

	"github.com/dr00tb/external-dns-webhook-njalla/internal/config"
	"github.com/dr00tb/external-dns-webhook-njalla/internal/njalla"
	"github.com/dr00tb/external-dns-webhook-njalla/internal/provider"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cfg, err := config.FromEnv(os.LookupEnv)
	if err != nil {
		log.Fatalf("Invalid configuration: %v", err)
	}
	level, err := log.ParseLevel(cfg.LogLevel)
	if err != nil {
		log.Fatalf("Invalid LOG_LEVEL: %v", err)
	}
	log.SetLevel(level)
	if cfg.LogFormat == "json" {
		log.SetFormatter(&log.JSONFormatter{})
	}

	p := provider.New(
		njalla.NewClient(cfg.APIToken),
		endpoint.NewDomainFilterWithExclusions(cfg.DomainFilter, cfg.ExcludeDomain),
		cfg.DefaultTTL,
		cfg.DryRun,
	)

	// The webhook API is unauthenticated and must only be reachable by the
	// external-dns container, hence the localhost default.
	hook := api.WebhookServer{Provider: p, MaxBodySize: 32 << 20}
	webhookMux := http.NewServeMux()
	webhookMux.HandleFunc("/", hook.NegotiateHandler)
	webhookMux.HandleFunc(api.UrlRecords, hook.RecordsHandler)
	webhookMux.HandleFunc(api.UrlAdjustEndpoints, hook.AdjustEndpointsHandler)

	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) }
	healthMux := http.NewServeMux()
	healthMux.HandleFunc("/healthz", ok)
	healthMux.HandleFunc("/readyz", ok)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	servers := []*http.Server{
		newServer(cfg.WebhookAddr, webhookMux, 5*time.Minute),
		newServer(cfg.HealthAddr, healthMux, 10*time.Second),
	}
	errc := make(chan error, len(servers))
	for _, s := range servers {
		listeners, err := listen(s.Addr)
		if err != nil {
			log.Fatalf("Cannot listen on %s: %v", s.Addr, err)
		}
		for _, l := range listeners {
			go func() { errc <- s.Serve(l) }()
		}
	}
	log.Infof("external-dns-webhook-njalla %s: webhook on %s, health on %s, dry-run=%t",
		version, cfg.WebhookAddr, cfg.HealthAddr, cfg.DryRun)

	exit := 0
	select {
	case <-ctx.Done():
		log.Info("Shutting down")
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Errorf("Server failed: %v", err)
			exit = 1
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(shutdownCtx)
	}
	os.Exit(exit)
}

// listen opens addr. The host "localhost" is opened on both loopback
// addresses, because Go would otherwise pick only one of them while a client
// dialling "localhost" may try the other.
func listen(addr string) ([]net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if host != "localhost" {
		l, err := net.Listen("tcp", addr)
		return []net.Listener{l}, err
	}
	var listeners []net.Listener
	var errs []error
	for _, ip := range []string{"127.0.0.1", "::1"} {
		l, err := net.Listen("tcp", net.JoinHostPort(ip, port))
		if err != nil {
			errs = append(errs, err) // e.g. no IPv6 on this host
			continue
		}
		listeners = append(listeners, l)
	}
	if len(listeners) == 0 {
		return nil, errors.Join(errs...)
	}
	return listeners, nil
}

// newServer builds an HTTP server. writeTimeout must cover the slowest
// handler: applying a large plan means many sequential Njalla API calls.
func newServer(addr string, h http.Handler, writeTimeout time.Duration) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       2 * time.Minute,
	}
}
