package main

import (
	"context"
	"errors"
	"flag"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/rhencloud/oc-zen-bypasser/internal/auth"
	"github.com/rhencloud/oc-zen-bypasser/internal/config"
	"github.com/rhencloud/oc-zen-bypasser/internal/logger"
	"github.com/rhencloud/oc-zen-bypasser/internal/pool"
	"github.com/rhencloud/oc-zen-bypasser/internal/proxy"
	"github.com/rhencloud/oc-zen-bypasser/internal/server"
	"github.com/rhencloud/oc-zen-bypasser/internal/stats"
	"github.com/rhencloud/oc-zen-bypasser/internal/webui"
)

var version = "1.18.31"

func main() {
	var cfgPath string
	flag.StringVar(&cfgPath, "config", "config.yaml", "path to config file")
	flag.Parse()

	log := logger.Init()
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Error("load config", "err", err.Error())
		os.Exit(1)
	}
	log.Info("config loaded", "listen", cfg.Server.Listen, "admin", cfg.Server.AdminListen,
		"upstream", cfg.Upstream.Base, "version", version)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st := stats.New()

	store, err := auth.OpenStore(cfg.Server.DBPath)
	if err != nil {
		log.Error("open store", "err", err.Error())
		os.Exit(1)
	}
	defer store.Close()

	var seed []auth.Key
	for _, kc := range cfg.Keys {
		enabled := true
		if kc.Enabled != nil {
			enabled = *kc.Enabled
		}
		k := auth.Key{Name: kc.Name, Token: kc.Key, Models: kc.Models, Enabled: enabled}
		if k.Name == "" {
			k.Name = "seed-" + time.Now().Format("150405")
		}
		seed = append(seed, k)
	}
	if err := store.Seed(seed); err != nil {
		log.Error("seed keys", "err", err.Error())
		os.Exit(1)
	}

	id := proxy.NewIdentity(cfg.Session.RotateEvery, "oc-zen-bypasser", version, runtime.GOOS, runtime.GOARCH)
	client := proxy.NewClient(cfg.Upstream.Base, id, cfg.Upstream.ApiKey, proxy.Timeouts{
		Connect:   cfg.Timeout.Connect,
		TLS:       cfg.Timeout.TLS,
		FirstByte: cfg.Timeout.FirstByte,
	})

	mc := proxy.NewModelCache(5*time.Minute, func(cctx context.Context) ([]proxy.Model, error) {
		return proxy.FetchModels(cctx, cfg.Upstream.Base, client.IdentityHeaders)
	})
	if err := mc.RefreshNow(ctx); err != nil {
		log.Warn("initial models fetch failed (will retry)", "err", err.Error())
	}
	go mc.Run(ctx)

	p := pool.NewPool(cfg.Pool.MinHealthy, cfg.Pool.Validate, cfg.Pool.CheckInterval)
	var providers []pool.Provider
	if len(cfg.Pool.Providers.Static.Proxies) > 0 {
		providers = append(providers, pool.NewStaticProvider("static", cfg.Pool.Providers.Static.Proxies))
	}
	if cfg.Pool.Providers.FreeSources.Enabled {
		urls := cfg.Pool.Providers.FreeSources.URLs
		if len(urls) == 0 {
			urls = pool.DefaultFreeSources()
		}
		providers = append(providers, pool.NewScrapeProvider("free", urls))
	}
	var localRefresher pool.Refresher
	if cfg.Pool.Providers.LocalIPv6.Enabled {
		lp, err := pool.NewLocalIPv6Provider(cfg.Pool.Providers.LocalIPv6.Prefix, cfg.Pool.Providers.LocalIPv6.Interface, cfg.Pool.Providers.LocalIPv6.Addresses)
		if err != nil {
			log.Error("localIPv6 pool init failed", "err", err.Error())
			os.Exit(1)
		}
		if lp.Prefix != nil || len(lp.Addresses) > 0 {
			prefix := ""
			if lp.Prefix != nil {
				prefix = lp.Prefix.String()
			}
			log.Info("local IPv6 pool", "prefix", prefix, "interface", lp.Interface, "size", lp.Size())
			localRefresher = lp
		} else {
			log.Warn("localIPv6 enabled but prefix not set, skipped")
		}
	}
	p.Refresh(ctx, providers)
	log.Info("proxy pool", "count", p.Count(), "providers", len(providers))
	go p.RunWithLocal(ctx, client.Probe, localRefresher, client.Forget)

	srv := server.New(cfg, store, p, client, mc, st, log)
	admin := webui.NewAdmin(cfg.Server.AdminToken, store, p, mc, st)

	rootHandler := srv.Handler()
	adminHandler := admin.Handler()
	mainHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cfg.Server.AdminListen == "" && (strings.HasPrefix(r.URL.Path, "/api/") || !strings.HasPrefix(r.URL.Path, "/v1/")) {
			adminHandler.ServeHTTP(w, r)
			return
		}
		rootHandler.ServeHTTP(w, r)
	})

	mainServer := &http.Server{Addr: cfg.Server.Listen, Handler: mainHandler}
	errCh := make(chan error, 2)
	mainLn, err := listenOn(cfg.Server.Listen)
	if err != nil {
		log.Error("listen main", "addr", cfg.Server.Listen, "err", err.Error())
		os.Exit(1)
	}
	go func() { errCh <- mainServer.Serve(mainLn) }()
	var adminServer *http.Server
	if cfg.Server.AdminListen != "" {
		adminServer = &http.Server{Addr: cfg.Server.AdminListen, Handler: adminHandler}
		adminLn, err := listenOn(cfg.Server.AdminListen)
		if err != nil {
			log.Error("listen admin", "addr", cfg.Server.AdminListen, "err", err.Error())
			os.Exit(1)
		}
		go func() { errCh <- adminServer.Serve(adminLn) }()
	}
	log.Info("servers started", "main", cfg.Server.Listen, "admin", cfg.Server.AdminListen)

	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server error", "err", err.Error())
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = mainServer.Shutdown(shutdownCtx)
	if adminServer != nil {
		_ = adminServer.Shutdown(shutdownCtx)
	}
	log.Info("bye")
}

func listenOn(name string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(name)
	if err != nil || port == "" || host == "" {
		return net.Listen("tcp", name)
	}
	if net.ParseIP(host) != nil {
		return net.Listen("tcp", name)
	}
	if iface, err := net.InterfaceByName(host); err == nil {
		addrs, err := iface.Addrs()
		if err == nil {
			for _, a := range addrs {
				ipn, ok := a.(*net.IPNet)
				if ok && ipn.IP.To4() == nil {
					return net.Listen("tcp", net.JoinHostPort(ipn.IP.String(), port))
				}
			}
		}
	}
	return net.Listen("tcp", name)
}
