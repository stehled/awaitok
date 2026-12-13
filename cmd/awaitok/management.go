package main

import (
	"awaitok/internal/catalog"
	"awaitok/internal/proposal"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"time"
)

func management(ctx context.Context, store *proposal.Store, metrics bool) http.Handler {
	mux := http.NewServeMux()
	for _, path := range []string{"/health", "/health/live", "/health/startup", "/health/ready"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			probe, cancel := context.WithTimeout(r.Context(), time.Second)
			defer cancel()
			if path != "/health/live" && path != "/health/startup" && (ctx.Err() != nil || store.Ready(probe) != nil) {
				w.WriteHeader(503)
				fmt.Fprintln(w, `{"status":"unavailable"}`)
				return
			}
			fmt.Fprintln(w, `{"status":"ok"}`)
		})
	}
	if metrics {
		mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			data, err := store.Metrics(ctx)
			if err != nil {
				http.Error(w, "unavailable", 503)
				return
			}
			w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
			fmt.Fprint(w, data)
		})
	}
	return mux
}
func healthcheck(path string) error {
	addr := catalog.DefaultManagement
	if path != "" {
		d, err := catalog.Load(path)
		if err != nil {
			return err
		}
		addr = d.Management.Listen
	}
	a, err := netip.ParseAddrPort(addr)
	if err != nil {
		return err
	}
	if a.Addr().IsUnspecified() {
		ip := "127.0.0.1"
		if a.Addr().Is6() {
			ip = "::1"
		}
		a = netip.AddrPortFrom(netip.MustParseAddr(ip), a.Port())
	}
	client := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get("http://" + a.String() + "/health/ready")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("not ready")
	}
	return nil
}
