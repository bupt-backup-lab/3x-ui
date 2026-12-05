package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	store, err := OpenStore(cfg.DBPath, cfg.Location)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer store.Close()

	client := NewXUIClient(cfg.PanelURL, cfg.PanelToken, cfg.InsecureTLS)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Seed IP cache before the first traffic sample for accurate single-IP attribution.
	pollIPsOnce(ctx, client, store)
	pollTrafficOnce(ctx, cfg, client, store)
	pollLogOnce(cfg, store)

	var wg sync.WaitGroup
	wg.Add(4)

	go func() {
		defer wg.Done()
		t := time.NewTicker(cfg.TrafficInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pollTrafficOnce(ctx, cfg, client, store)
			}
		}
	}()

	go func() {
		defer wg.Done()
		t := time.NewTicker(cfg.IPInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pollIPsOnce(ctx, client, store)
			}
		}
	}()

	go func() {
		defer wg.Done()
		if cfg.AccessLogPath == "" {
			return
		}
		t := time.NewTicker(cfg.LogInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pollLogOnce(cfg, store)
			}
		}
	}()

	go func() {
		defer wg.Done()
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := store.PruneOldData(time.Now(), cfg.SpeedRetentionDays, cfg.DomainRetentionDays); err != nil {
					log.Printf("prune old data failed: %v", err)
				}
			}
		}
	}()

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           NewServer(cfg, store).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("xui-monitor listening on http://%s (base=%q, panel=%s, access_log=%q)",
		cfg.ListenAddr, cfg.BasePath, cfg.PanelURL, cfg.AccessLogPath)

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http server: %v", err)
	}
	wg.Wait()
}

func pollIPsOnce(ctx context.Context, client *XUIClient, store *Store) {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	ips, err := client.FetchClientIPs(reqCtx)
	if err != nil {
		log.Printf("poll client IPs failed: %v", err)
		return
	}
	if err := store.UpsertClientIPs(time.Now(), ips); err != nil {
		log.Printf("save client IPs failed: %v", err)
	}
}

func pollTrafficOnce(ctx context.Context, cfg *Config, client *XUIClient, store *Store) {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	snap, err := client.FetchTrafficSnapshot(reqCtx)
	if err != nil {
		log.Printf("poll traffic snapshot failed: %v", err)
		return
	}
	seeder := func(email string) (int64, int64, bool) {
		hCtx, hCancel := context.WithTimeout(ctx, 5*time.Second)
		defer hCancel()
		h, err := client.FetchUsageHistory(hCtx, email)
		if err != nil || h == nil {
			return 0, 0, false
		}
		return h.LifetimeUp, h.LifetimeDown, true
	}
	if err := store.ApplyTrafficSnapshot(time.Now(), snap, cfg.BucketSeconds, seeder); err != nil {
		log.Printf("save traffic snapshot failed: %v", err)
	}
}

func pollLogOnce(cfg *Config, store *Store) {
	if cfg.AccessLogPath == "" {
		return
	}
	cursor, err := store.GetLogCursor(cfg.AccessLogPath)
	if err != nil {
		log.Printf("load log cursor failed: %v", err)
		return
	}
	hits, nextCursor, err := TailAccessLog(cfg.AccessLogPath, cursor, cfg.Location)
	if err != nil {
		log.Printf("tail access log failed: %v", err)
		return
	}
	if len(hits) > 0 {
		if err := store.RecordDomainHits(hits); err != nil {
			log.Printf("save domain hits failed: %v", err)
			return
		}
	}
	if nextCursor.Offset != cursor.Offset || nextCursor.Inode != cursor.Inode {
		if err := store.SaveLogCursor(nextCursor); err != nil {
			log.Printf("save log cursor failed: %v", err)
		}
	}
}
