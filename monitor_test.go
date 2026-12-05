package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	loc := time.FixedZone("CST", 8*3600)
	dbPath := filepath.Join(t.TempDir(), "test.db")
	s, err := OpenStore(dbPath, loc)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestApplyTrafficSnapshot_SeedDeltaAndReset(t *testing.T) {
	store := openTestStore(t)
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, store.loc)

	seeder := func(email string) (int64, int64, bool) {
		if email == "alice" {
			return 1000, 5000, true
		}
		return 0, 0, false
	}

	// First poll seeds totals without polluting today's daily traffic.
	err := store.ApplyTrafficSnapshot(t0, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 200, Down: 800, Total: 10000},
		},
		OnlineTree: map[string][]string{"panel-guid-1": {"alice"}},
	}, 60, seeder)
	if err != nil {
		t.Fatalf("first poll: %v", err)
	}

	ov, err := store.GetOverview("2026-12-05", 30)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if ov.OnlineClients != 1 || !ov.Clients[0].Online {
		t.Fatalf("expected alice online via OnlineTree, got onlineClients=%d client=%+v", ov.OnlineClients, ov.Clients[0])
	}
	if len(ov.Clients) != 1 || ov.Clients[0].TotalUp != 1000 || ov.Clients[0].TotalDown != 5000 {
		t.Fatalf("unexpected seeded totals: %+v", ov.Clients)
	}
	if ov.Clients[0].TodayUp != 0 || ov.Clients[0].TodayDown != 0 {
		t.Fatalf("expected 0 today traffic on seed poll, got up=%d down=%d", ov.Clients[0].TodayUp, ov.Clients[0].TodayDown)
	}

	// Second poll records delta (+300 up, +700 down).
	t1 := t0.Add(30 * time.Second)
	err = store.ApplyTrafficSnapshot(t1, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 500, Down: 1500, Total: 10000},
		},
	}, 60, nil)
	if err != nil {
		t.Fatalf("second poll: %v", err)
	}

	// Third poll simulates resetTraffic in 3x-ui (counters dropped below last raw values).
	t2 := t0.Add(75 * time.Second)
	err = store.ApplyTrafficSnapshot(t2, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 100, Down: 250, Total: 10000},
		},
	}, 60, nil)
	if err != nil {
		t.Fatalf("third poll: %v", err)
	}

	detail, err := store.GetClientDetail("alice")
	if err != nil {
		t.Fatalf("GetClientDetail: %v", err)
	}
	if detail.TotalUp != 1400 || detail.TotalDown != 5950 {
		t.Fatalf("total mismatch after reset: got (%d, %d), want (1400, 5950)", detail.TotalUp, detail.TotalDown)
	}
	if len(detail.Daily) != 1 || detail.Daily[0].Up != 400 || detail.Daily[0].Down != 950 {
		t.Fatalf("daily mismatch: %+v", detail.Daily)
	}

	speed, err := store.GetClientSpeed("alice", "2026-12-05", 60, 60)
	if err != nil {
		t.Fatalf("GetClientSpeed: %v", err)
	}
	if speed.DayUp != 400 || speed.DayDown != 950 || len(speed.Points) != 2 {
		t.Fatalf("speed series mismatch: %+v", speed)
	}
}

func TestUpsertClientIPsAndSingleIPAttribution(t *testing.T) {
	store := openTestStore(t)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, store.loc)

	// Single IP active -> traffic delta attributed to 1.2.3.4.
	if err := store.UpsertClientIPs(now, map[string][]ClientIPEntry{
		"bob": {{IP: "1.2.3.4", Timestamp: now.Unix()}},
	}); err != nil {
		t.Fatalf("UpsertClientIPs: %v", err)
	}
	_ = store.ApplyTrafficSnapshot(now, &TrafficSnapshot{
		Clients: []ClientTrafficRow{{Email: "bob", Enable: true, Up: 100, Down: 200}},
	}, 60, nil)
	_ = store.ApplyTrafficSnapshot(now.Add(15*time.Second), &TrafficSnapshot{
		Clients: []ClientTrafficRow{{Email: "bob", Enable: true, Up: 400, Down: 700}},
	}, 60, nil)

	// Two IPs active concurrently -> delta should NOT be attributed to either IP.
	t2 := now.Add(30 * time.Second)
	if err := store.UpsertClientIPs(t2, map[string][]ClientIPEntry{
		"bob": {
			{IP: "1.2.3.4", Timestamp: t2.Unix()},
			{IP: "5.6.7.8", Timestamp: t2.Unix()},
		},
	}); err != nil {
		t.Fatalf("UpsertClientIPs 2: %v", err)
	}
	_ = store.ApplyTrafficSnapshot(t2.Add(5*time.Second), &TrafficSnapshot{
		Clients: []ClientTrafficRow{{Email: "bob", Enable: true, Up: 900, Down: 1700}},
	}, 60, nil)

	detail, err := store.GetClientDetail("bob")
	if err != nil {
		t.Fatalf("GetClientDetail: %v", err)
	}
	if len(detail.IPs) != 2 {
		t.Fatalf("expected 2 IPs, got %d", len(detail.IPs))
	}
	for _, row := range detail.IPs {
		if row.IP == "1.2.3.4" && (row.ApproxUp != 300 || row.ApproxDown != 500) {
			t.Fatalf("expected 1.2.3.4 approx=(300,500), got (%d,%d)", row.ApproxUp, row.ApproxDown)
		}
		if row.IP == "5.6.7.8" && (row.ApproxUp != 0 || row.ApproxDown != 0) {
			t.Fatalf("expected 5.6.7.8 approx=(0,0), got (%d,%d)", row.ApproxUp, row.ApproxDown)
		}
	}
}

func TestTailAccessLog_ParseAndTruncation(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	logPath := filepath.Join(t.TempDir(), "access.log")

	lines := "2026/12/05 14:01:02.123456 from 1.2.3.4:555 accepted tcp:www.google.com:443 [in-443 >> direct] email: alice\n" +
		"2026/12/05 14:01:03.123456 from [2001:db8::1]:555 accepted tcp:api.github.com:443 [in-443 >> direct] email: alice\n" +
		"2026/12/05 14:01:04.000000 from 127.0.0.1:1234 accepted tcp:127.0.0.1:62789 [api -> api]\n"
	if err := os.WriteFile(logPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	hits, cur, err := TailAccessLog(logPath, LogCursor{Path: logPath}, loc)
	if err != nil {
		t.Fatalf("TailAccessLog 1: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %d", len(hits))
	}
	if hits[0].Domain != "www.google.com" || hits[1].Domain != "api.github.com" {
		t.Fatalf("unexpected domains: %+v", hits)
	}

	// Simulate PruneXrayLogsJob truncating file to 0 bytes, then writing a smaller new line.
	newLine := "2026/12/05 15:00:00.000000 from 1.2.3.4:666 accepted tcp:example.org:8443 [in-443 >> direct] email: bob\n"
	if err := os.WriteFile(logPath, []byte(newLine), 0o600); err != nil {
		t.Fatal(err)
	}
	hits2, cur2, err := TailAccessLog(logPath, cur, loc)
	if err != nil {
		t.Fatalf("TailAccessLog after truncate: %v", err)
	}
	if len(hits2) != 1 || hits2[0].Domain != "example.org:8443" || hits2[0].Email != "bob" {
		t.Fatalf("unexpected hits after truncate: %+v", hits2)
	}
	if cur2.Offset != int64(len(newLine)) {
		t.Fatalf("expected offset=%d, got %d", len(newLine), cur2.Offset)
	}
}

func TestServerAuthAndSubpathAPI(t *testing.T) {
	store := openTestStore(t)
	now := time.Date(2026, 12, 5, 16, 0, 0, 0, store.loc)
	_ = store.ApplyTrafficSnapshot(now, &TrafficSnapshot{
		Clients: []ClientTrafficRow{{Email: "alice", Enable: true, Up: 100, Down: 200}},
	}, 60, nil)
	_ = store.RecordDomainHits([]DomainHit{
		{Date: "2026-12-05", Email: "alice", Domain: "google.com", Outbound: "direct", UnixSec: now.Unix()},
	})

	cfg := &Config{
		BasePath:      "/mon-secret",
		AuthToken:     "s3cr3t",
		BucketSeconds: 60,
		Location:      store.loc,
	}
	handler := NewServer(cfg, store).Handler()

	// BasePath without trailing slash redirects.
	req := httptest.NewRequest(http.MethodGet, "/mon-secret", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/mon-secret/" {
		t.Fatalf("expected redirect to /mon-secret/, got %d %q", rec.Code, rec.Header().Get("Location"))
	}

	// Unauthenticated API request returns 401.
	req = httptest.NewRequest(http.MethodGet, "/mon-secret/api/overview", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	// Bearer token succeeds for Violentmonkey batch-summary API.
	req = httptest.NewRequest(http.MethodGet, "/mon-secret/api/clients/batch-summary?date=2026-12-05", nil)
	req.Header.Set("Authorization", "Bearer s3cr3t")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with bearer, got %d: %s", rec.Code, rec.Body.String())
	}

	// Cookie login flow works for Web UI.
	loginBody, _ := json.Marshal(map[string]string{"password": "s3cr3t"})
	req = httptest.NewRequest(http.MethodPost, "/mon-secret/api/login", bytes.NewReader(loginBody))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(rec.Result().Cookies()) == 0 {
		t.Fatalf("login failed: code=%d cookies=%d", rec.Code, len(rec.Result().Cookies()))
	}
	cookie := rec.Result().Cookies()[0]

	req = httptest.NewRequest(http.MethodGet, "/mon-secret/api/client/domains?email=alice&date=all", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with cookie, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/mon-secret/api/search?q=google", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/search, got %d: %s", rec.Code, rec.Body.String())
	}
	var searchOut GlobalSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &searchOut); err != nil {
		t.Fatalf("decode search json: %v", err)
	}
	if len(searchOut.Domains) != 1 || searchOut.Domains[0].Domain != "google.com" {
		t.Fatalf("unexpected search results: %+v", searchOut)
	}
}

func TestMetadataServerStatusSearchAndDomainFilters(t *testing.T) {
	store := openTestStore(t)
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, store.loc)

	if err := store.ApplyTrafficSnapshot(now, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 100, Down: 200, Total: 10000},
		},
	}, 60, nil); err != nil {
		t.Fatalf("snapshot 1: %v", err)
	}
	if err := store.ApplyTrafficSnapshot(now.Add(20*time.Second), &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 400, Down: 600, Total: 10000},
		},
	}, 60, nil); err != nil {
		t.Fatalf("snapshot 2: %v", err)
	}

	if err := store.UpsertClientMetadata([]ClientMetaRow{
		{Email: "alice", Group: "vip-team", Comment: "laptop"},
	}); err != nil {
		t.Fatalf("UpsertClientMetadata: %v", err)
	}

	st := &ServerStatus{CPU: 12.5, Uptime: 3600}
	st.Xray.State = "running"
	st.Xray.Version = "25.1.1"
	st.Mem.Current = 256 * 1024 * 1024
	st.Mem.Total = 1024 * 1024 * 1024
	store.SetServerStatus(st)

	if err := store.UpsertClientIPs(now, map[string][]ClientIPEntry{
		"alice": {{IP: "203.0.113.10", Timestamp: now.Unix()}},
	}); err != nil {
		t.Fatalf("UpsertClientIPs: %v", err)
	}

	if err := store.RecordDomainHits([]DomainHit{
		{Date: "2026-12-06", Email: "alice", Domain: "1.1.1.1:53", Outbound: "direct", UnixSec: now.Unix()},
		{Date: "2026-12-06", Email: "alice", Domain: "ads.example.com", Outbound: "blocked", UnixSec: now.Unix() + 1},
		{Date: "2026-12-06", Email: "alice", Domain: "www.google.com", Outbound: "direct", UnixSec: now.Unix() + 2},
	}); err != nil {
		t.Fatalf("RecordDomainHits: %v", err)
	}

	ov, err := store.GetOverview("2026-12-06", 14)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if ov.ServerStatus == nil || ov.ServerStatus.Xray.State != "running" {
		t.Fatalf("expected server status running, got %+v", ov.ServerStatus)
	}
	if len(ov.AvailableGroups) != 1 || ov.AvailableGroups[0] != "vip-team" {
		t.Fatalf("unexpected groups: %+v", ov.AvailableGroups)
	}
	if len(ov.Clients) != 1 || ov.Clients[0].Group != "vip-team" || ov.Clients[0].Comment != "laptop" {
		t.Fatalf("unexpected client metadata: %+v", ov.Clients)
	}
	if len(ov.DailySeries) != 1 || ov.DailySeries[0].Up != 300 || ov.DailySeries[0].Down != 400 {
		t.Fatalf("unexpected daily series: %+v", ov.DailySeries)
	}

	domFiltered, err := store.GetClientDomains("alice", "2026-12-06", "", "", true, 100)
	if err != nil {
		t.Fatalf("GetClientDomains hideIP: %v", err)
	}
	if domFiltered.Total != 2 || domFiltered.TotalHits != 2 {
		t.Fatalf("expected 2 non-IP domains, got %+v", domFiltered)
	}

	domBlocked, err := store.GetClientDomains("alice", "all", "", "blocked", true, 100)
	if err != nil {
		t.Fatalf("GetClientDomains blocked: %v", err)
	}
	if len(domBlocked.Domains) != 1 || domBlocked.Domains[0].Domain != "ads.example.com" {
		t.Fatalf("expected ads.example.com blocked, got %+v", domBlocked.Domains)
	}

	gs, err := store.SearchGlobal("203.0.113", 20)
	if err != nil {
		t.Fatalf("SearchGlobal IP: %v", err)
	}
	if len(gs.IPs) != 1 || gs.IPs[0].Email != "alice" {
		t.Fatalf("expected IP search match for alice, got %+v", gs)
	}
}

func TestFetchOnlineClients(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/base/panel/api/clients/onlines" {
			_, _ = w.Write([]byte(`{"success":true,"msg":"","obj":["mokakaka","Jakabo"]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := NewXUIClient(srv.URL+"/base", "tok", false)
	emails, err := c.FetchOnlineClients(context.Background())
	if err != nil {
		t.Fatalf("FetchOnlineClients: %v", err)
	}
	if len(emails) != 2 || emails[0] != "mokakaka" || emails[1] != "Jakabo" {
		t.Fatalf("unexpected online emails: %+v", emails)
	}
}
