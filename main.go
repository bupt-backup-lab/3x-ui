package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Version is overridden at build time via -ldflags "-X main.Version=...".
var Version = "v2.8.0"

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}
	if cfg.ShowVersion {
		fmt.Printf("xui-monitor %s\n", Version)
		return
	}

	if cleanupLog, err := setupLogging(cfg.LogFile); err != nil {
		log.Fatalf("setup logging: %v", err)
	} else if cleanupLog != nil {
		defer cleanupLog()
	}

	store, err := OpenStore(cfg.DBPath, cfg.Location)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer store.Close()
	store.SetTrafficMultiplierMasterEnabled(cfg.TrafficMultiplierEnabled)

	if err := store.SeedDailyQuotaDefaults(cfg.DefaultDailyQuotaB); err != nil {
		log.Printf("seed daily quota defaults failed: %v", err)
	}

	client := NewXUIClient(cfg.PanelURL, cfg.PanelToken, cfg.InsecureTLS)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var reconcileMu sync.Mutex
	reconcileOnce := func(runCtx context.Context) (*ReconcileResult, error) {
		reconcileMu.Lock()
		defer reconcileMu.Unlock()
		reqCtx, cancel := context.WithTimeout(runCtx, 15*time.Second)
		defer cancel()
		return store.ReconcileDailyQuotas(reqCtx, time.Now(), cfg.DailyQuotaEnabled, client)
	}

	var pollTrafficMu sync.Mutex
	pollAndFlushTraffic := func(runCtx context.Context, forceFlush bool) (*MultiplierFlushResult, error) {
		pollTrafficMu.Lock()
		defer pollTrafficMu.Unlock()
		snap := pollTrafficOnce(runCtx, cfg, client, store)
		if snap == nil {
			return &MultiplierFlushResult{Flushed: []string{}}, nil
		}
		// Run daily quota enforcement immediately after sampling so over-limit clients are paused without waiting on multiplier writeback.
		if !forceFlush {
			if _, err := reconcileOnce(runCtx); err != nil {
				log.Printf("daily quota reconcile failed: %v", err)
			}
		}
		reqCtx, cancel := context.WithTimeout(runCtx, 15*time.Second)
		defer cancel()
		return store.ReconcileMultipliers(reqCtx, time.Now(), cfg.TrafficMultiplierEnabled, snap, client, forceFlush)
	}

	// Seed IP & metadata caches before the first traffic sample for accurate single-IP attribution and group rule lookup.
	pollIPsOnce(ctx, client, store)
	pollMetaOnce(ctx, client, store)
	if _, err := pollAndFlushTraffic(ctx, false); err != nil {
		log.Printf("traffic multiplier reconcile failed: %v", err)
	}
	pollServerStatusOnce(ctx, client, store)
	pollLogOnce(cfg, store)

	var wg sync.WaitGroup
	wg.Add(6)

	go func() {
		defer wg.Done()
		t := time.NewTicker(cfg.TrafficInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, err := pollAndFlushTraffic(ctx, false); err != nil {
					log.Printf("traffic multiplier reconcile failed: %v", err)
				}
				pollServerStatusOnce(ctx, client, store)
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
		t := time.NewTicker(cfg.MetaInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				pollMetaOnce(ctx, client, store)
			}
		}
	}()

	go func() {
		defer wg.Done()
		for {
			nowLocal := time.Now().In(cfg.Location)
			nextMidnight := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day()+1, 0, 0, 2, 0, cfg.Location)
			wait := time.Until(nextMidnight)
			if wait < time.Second {
				wait = time.Second
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				if _, err := reconcileOnce(ctx); err != nil {
					log.Printf("midnight daily quota reconcile failed: %v", err)
				}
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
		Handler:           NewServer(cfg, store, reconcileOnce).WithMultiplierFlush(pollAndFlushTraffic).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("xui-monitor %s listening on http://%s (base=%q, panel=%s, access_log=%q, log_file=%q, daily_quota=%v, traffic_multiplier=%v, speed_retention=%dd, domain_retention=%dd)",
		Version, cfg.ListenAddr, cfg.BasePath, cfg.PanelURL, cfg.AccessLogPath, cfg.LogFile, cfg.DailyQuotaEnabled, cfg.TrafficMultiplierEnabled, cfg.SpeedRetentionDays, cfg.DomainRetentionDays)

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

func setupLogging(logFile string) (func(), error) {
	log.SetFlags(log.LstdFlags)
	if logFile == "" {
		return nil, nil
	}
	if dir := filepath.Dir(logFile); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	log.SetOutput(io.MultiWriter(os.Stdout, f))
	return func() { _ = f.Close() }, nil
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

func pollTrafficOnce(ctx context.Context, cfg *Config, client *XUIClient, store *Store) *TrafficSnapshot {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	snap, err := client.FetchTrafficSnapshot(reqCtx)
	if err != nil {
		log.Printf("poll traffic snapshot failed: %v", err)
		return nil
	}
	if onlines, err := client.FetchOnlineClients(reqCtx); err != nil {
		log.Printf("poll online clients failed: %v", err)
	} else if len(onlines) > 0 {
		snap.OnlineEmails = append(snap.OnlineEmails, onlines...)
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
		return nil
	}
	return snap
}

func pollMetaOnce(ctx context.Context, client *XUIClient, store *Store) {
	reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	list, err := client.FetchClientMetadata(reqCtx)
	if err != nil {
		log.Printf("poll client metadata failed: %v", err)
		return
	}
	if err := store.UpsertClientMetadata(list); err != nil {
		log.Printf("save client metadata failed: %v", err)
	}
}

func pollServerStatusOnce(ctx context.Context, client *XUIClient, store *Store) {
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	st, err := client.FetchServerStatus(reqCtx)
	if err != nil {
		return
	}
	store.SetServerStatus(st)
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
	for batch := 0; batch < 16; batch++ {
		hits, nextCursor, hasMore, err := TailAccessLogChunk(cfg.AccessLogPath, cursor, cfg.Location, DefaultLogBatchBytes)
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
				return
			}
		}
		cursor = nextCursor
		if !hasMore {
			break
		}
	}
}
