package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

	domFiltered, err := store.GetClientDomains("alice", "2026-12-06", "", "", "", true, 100)
	if err != nil {
		t.Fatalf("GetClientDomains hideIP: %v", err)
	}
	if domFiltered.Total != 2 || domFiltered.TotalHits != 2 {
		t.Fatalf("expected 2 non-IP domains, got %+v", domFiltered)
	}

	domBlocked, err := store.GetClientDomains("alice", "all", "", "blocked", "", true, 100)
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

func TestIPv6NormalizationAndMigration(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	dbPath := filepath.Join(t.TempDir(), "ipv6.db")
	s, err := OpenStore(dbPath, loc)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}

	// Simulate legacy bracketed IPv6 rows already persisted in SQLite.
	if _, err := s.db.Exec(`INSERT INTO client_ip_history (email, ip, first_seen, last_seen, hits, approx_up, approx_down) VALUES (?, ?, 100, 200, 3, 10, 20)`,
		"alice", "[2001:db8::1]"); err != nil {
		t.Fatalf("seed legacy bracketed IPv6: %v", err)
	}
	_ = s.Close()

	// Reopening runs migrate() -> normalizeStoredIPv6().
	s2, err := OpenStore(dbPath, loc)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer s2.Close()

	now := time.Now()
	if err := s2.UpsertClientIPs(now, map[string][]ClientIPEntry{
		"alice": {{IP: "[2001:db8:0:0::1]", Timestamp: now.Unix()}},
	}); err != nil {
		t.Fatalf("UpsertClientIPs: %v", err)
	}

	detail, err := s2.GetClientDetail("alice", 60)
	if err != nil {
		t.Fatalf("GetClientDetail: %v", err)
	}
	if len(detail.IPs) != 1 || detail.IPs[0].IP != "2001:db8::1" || detail.IPs[0].Hits != 4 {
		t.Fatalf("expected merged canonical IPv6 without brackets and hits=4, got %+v", detail.IPs)
	}
}

func TestDomainAutoTaggingAndChunkedTail(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	logPath := filepath.Join(t.TempDir(), "chunk.log")
	lines := strings.Join([]string{
		"2026/12/06 11:00:00.100000 from 1.2.3.4:100 accepted tcp:chatgpt.com:443 [in >> direct] email: alice",
		"2026/12/06 11:00:01.100000 from 1.2.3.4:101 accepted tcp:gateway.icloud.com:443 [in >> direct] email: alice",
		"2026/12/06 11:00:02.100000 from 1.2.3.4:102 accepted tcp:www.youtube.com:443 [in >> direct] email: alice",
		"2026/12/06 11:00:03.100000 from 1.2.3.4:103 accepted udp:stun.l.google.com:19302 [in >> direct] email: alice",
		"2026/12/06 11:00:04.100000 from 1.2.3.4:104 accepted udp:203.0.113.9:51820 [in >> direct] email: alice",
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	// Read with tiny chunk size so TailAccessLogChunk exercises multi-chunk pagination.
	var allHits []DomainHit
	cur := LogCursor{Path: logPath}
	for i := 0; i < 10; i++ {
		chunk, nextCur, more, err := TailAccessLogChunk(logPath, cur, loc, 180)
		if err != nil {
			t.Fatalf("TailAccessLogChunk %d: %v", i, err)
		}
		allHits = append(allHits, chunk...)
		cur = nextCur
		if !more {
			break
		}
	}
	if len(allHits) != 5 {
		t.Fatalf("expected 5 chunked hits, got %d", len(allHits))
	}

	store := openTestStore(t)
	if err := store.RecordDomainHits(allHits); err != nil {
		t.Fatalf("RecordDomainHits: %v", err)
	}

	aiRes, err := store.GetClientDomains("alice", "2026-12-06", "", "", "ai", false, 50)
	if err != nil {
		t.Fatalf("GetClientDomains ai: %v", err)
	}
	if aiRes.Total != 1 || aiRes.Domains[0].Domain != "chatgpt.com" {
		t.Fatalf("expected chatgpt.com under ai tag, got %+v", aiRes)
	}
	if aiRes.TagCounts["apple"] != 1 || aiRes.TagCounts["google"] != 2 || aiRes.TagCounts["udp-punch"] != 2 {
		t.Fatalf("unexpected tagCounts: %+v", aiRes.TagCounts)
	}

	udpRes, err := store.GetClientDomains("alice", "2026-12-06", "", "", "udp-punch", false, 50)
	if err != nil {
		t.Fatalf("GetClientDomains udp-punch: %v", err)
	}
	if udpRes.Total != 2 {
		t.Fatalf("expected 2 udp-punch targets, got %+v", udpRes)
	}
}

func TestSpeedGapSpreadAndDailyPeaks(t *testing.T) {
	store := openTestStore(t)
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, store.loc)

	_ = store.ApplyTrafficSnapshot(t0, &TrafficSnapshot{
		Clients: []ClientTrafficRow{{Email: "bob", Enable: true, Up: 100, Down: 200}},
	}, 60, nil)

	// Simulate a 5-minute downtime gap (300s > 2*60s) with 500 up / 1000 down.
	t1 := t0.Add(5 * time.Minute)
	_ = store.ApplyTrafficSnapshot(t1, &TrafficSnapshot{
		Clients: []ClientTrafficRow{{Email: "bob", Enable: true, Up: 600, Down: 1200}},
	}, 60, nil)

	sp, err := store.GetClientSpeed("bob", "2026-12-06", 60, 60)
	if err != nil {
		t.Fatalf("GetClientSpeed: %v", err)
	}
	if sp.DayUp != 500 || sp.DayDown != 1000 {
		t.Fatalf("expected exact daily sum (500,1000), got (%d,%d)", sp.DayUp, sp.DayDown)
	}
	if len(sp.Points) != 5 {
		t.Fatalf("expected traffic spread across 5 buckets, got %d points: %+v", len(sp.Points), sp.Points)
	}

	detail, err := store.GetClientDetail("bob", 60)
	if err != nil {
		t.Fatalf("GetClientDetail: %v", err)
	}
	if len(detail.Daily) != 1 || detail.Daily[0].PeakDownBps <= 0 {
		t.Fatalf("expected daily peak speed populated, got %+v", detail.Daily)
	}
}

func TestExtendedDomainTaggingRules(t *testing.T) {
	// UDP:443 (QUIC) must NOT be misclassified as udp-punch.
	quicTags := ClassifyDomainTags("104.18.10.118", "direct", "udp")
	if hasTag(quicTags, "udp-punch") || !hasTag(quicTags, "ip") {
		t.Fatalf("QUIC udp:443 should not get udp-punch tag, got %v", quicTags)
	}

	// Bracketed IPv6:3478 from logtail and legacy unbracketed IPv6:3478 both get udp-punch.
	hit, ok := ParseAccessLogLine("2026/12/06 12:00:00 from 1.2.3.4:100 accepted udp:[2607:f740:50::ca4]:3478 [in >> direct] email: alice", time.UTC)
	if !ok || hit.Domain != "[2607:f740:50::ca4]:3478" {
		t.Fatalf("unexpected IPv6+port parse result: ok=%v hit=%+v", ok, hit)
	}
	if tags := ClassifyDomainTags(hit.Domain, hit.Outbound, hit.Proto); !hasTag(tags, "udp-punch") {
		t.Fatalf("expected udp-punch for bracketed IPv6:3478, got %v", tags)
	}
	if tags := ClassifyDomainTags("2607:f740:50::ca4:3478", "direct", ""); !hasTag(tags, "udp-punch") {
		t.Fatalf("expected udp-punch for legacy unbracketed IPv6:3478, got %v", tags)
	}

	// New ecosystem tags: microsoft, dev, cn, mail, apple CN & 17/8.
	cases := []struct {
		domain string
		want   string
	}{
		{"v10.events.data.microsoft.com", "microsoft"},
		{"desktop.docker.com", "dev"},
		{"api.github.com", "dev"},
		{"gateway.icloud.com.cn", "apple"},
		{"gateway.icloud.com.cn", "cn"},
		{"17.253.82.71", "apple"},
		{"appleimap.163.com:993", "mail"},
		{"appleimap.163.com:993", "cn"},
		{"daily-cloudcode-pa.googleapis.com", "ai"},
	}
	for _, tc := range cases {
		got := ClassifyDomainTags(tc.domain, "direct", "tcp")
		if !hasTag(got, tc.want) {
			t.Errorf("ClassifyDomainTags(%q) = %v, want tag %q", tc.domain, got, tc.want)
		}
	}
}

func TestActiveIPTrackingAndSpeedDayBounds(t *testing.T) {
	store := openTestStore(t)
	now := time.Now().In(store.loc)
	today := now.Format("2006-01-02")

	_ = store.ApplyTrafficSnapshot(now.Add(-2*time.Minute), &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 100, Down: 200},
			{Email: "bob", Enable: true, Up: 100, Down: 200},
		},
	}, 60, nil)
	_ = store.ApplyTrafficSnapshot(now.Add(-10*time.Second), &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 300, Down: 600},
			{Email: "bob", Enable: true, Up: 500, Down: 900},
		},
	}, 60, nil)

	// alice has 1 active IP (30s ago) and 1 stale IP (1h ago).
	// bob has 1 IP from clientIps (20s ago).
	if err := store.UpsertClientIPs(now, map[string][]ClientIPEntry{
		"alice": {
			{IP: "203.0.113.10", Timestamp: now.Add(-30 * time.Second).Unix()},
			{IP: "203.0.113.11", Timestamp: now.Add(-1 * time.Hour).Unix()},
		},
		"bob": {
			{IP: "198.51.100.20", Timestamp: now.Add(-20 * time.Second).Unix()},
		},
	}); err != nil {
		t.Fatalf("UpsertClientIPs: %v", err)
	}

	// ParseAccessLogLine captures non-loopback source IP and ignores loopback.
	tsLine := now.Add(-5 * time.Second).Format("2006/01/02 15:04:05.000000")
	hitReal, ok := ParseAccessLogLine(tsLine+" from [2001:db8::99]:54321 accepted tcp:example.com:443 [in >> direct] email: bob", store.loc)
	if !ok || hitReal.ClientIP != "2001:db8::99" {
		t.Fatalf("expected ClientIP 2001:db8::99, got ok=%v hit=%+v", ok, hitReal)
	}
	hitLoop, ok := ParseAccessLogLine(tsLine+" from 127.0.0.1:12345 accepted tcp:example.com:443 [in >> direct] email: bob", store.loc)
	if !ok || hitLoop.ClientIP != "" {
		t.Fatalf("expected empty ClientIP for loopback, got ok=%v hit=%+v", ok, hitLoop)
	}
	if err := store.RecordDomainHits([]DomainHit{hitReal, hitLoop}); err != nil {
		t.Fatalf("RecordDomainHits: %v", err)
	}

	ov, err := store.GetOverview(today, 14)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if ov.ActiveIPs != 3 || len(ov.ActiveIPList) != 3 {
		t.Fatalf("expected 3 node-wide active IPs, got count=%d list=%+v", ov.ActiveIPs, ov.ActiveIPList)
	}
	clientMap := make(map[string]ClientOverviewEntry)
	for _, c := range ov.Clients {
		clientMap[c.Email] = c
	}
	if clientMap["alice"].ActiveIPCount != 1 || clientMap["alice"].IPCount != 2 {
		t.Fatalf("unexpected alice IP counts: %+v", clientMap["alice"])
	}
	if clientMap["bob"].ActiveIPCount != 2 {
		t.Fatalf("unexpected bob active IP count: %+v", clientMap["bob"])
	}

	detailAlice, err := store.GetClientDetail("alice", 60)
	if err != nil {
		t.Fatalf("GetClientDetail alice: %v", err)
	}
	if detailAlice.ActiveIPCount != 1 || len(detailAlice.ActiveIPs) != 1 || detailAlice.ActiveIPs[0].IP != "203.0.113.10" {
		t.Fatalf("unexpected alice detail active IPs: %+v", detailAlice)
	}
	if len(detailAlice.IPs) != 2 || !detailAlice.IPs[0].IsActive || detailAlice.IPs[1].IsActive {
		t.Fatalf("expected only first IP active in alice history: %+v", detailAlice.IPs)
	}

	handler := NewServer(&Config{BucketSeconds: 60, Location: store.loc}, store).Handler()
	req := httptest.NewRequest(http.MethodGet, "/api/clients/batch-summary?date="+today, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch-summary status=%d body=%s", rec.Code, rec.Body.String())
	}
	var batchBody struct {
		ActiveUniqueIPs int                           `json:"activeUniqueIps"`
		Clients         map[string]ClientBatchSummary `json:"clients"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &batchBody); err != nil {
		t.Fatalf("decode batch-summary: %v", err)
	}
	if batchBody.ActiveUniqueIPs != 3 || batchBody.Clients["bob"].ActiveIPCount != 2 {
		t.Fatalf("unexpected batch-summary active IPs: %+v", batchBody)
	}

	sp, err := store.GetClientSpeed("alice", today, 60, 60)
	if err != nil {
		t.Fatalf("GetClientSpeed: %v", err)
	}
	if sp.DayEnd-sp.DayStart != 86400 {
		t.Fatalf("expected 24h DayStart/DayEnd bounds, got start=%d end=%d", sp.DayStart, sp.DayEnd)
	}
}

type mockPanelClient struct {
	disabledCalls [][]string
	enabledCalls  [][]string
}

func (m *mockPanelClient) BulkDisable(_ context.Context, emails []string) (*BulkSetEnableResult, error) {
	cp := append([]string(nil), emails...)
	m.disabledCalls = append(m.disabledCalls, cp)
	return &BulkSetEnableResult{Changed: len(cp)}, nil
}

func (m *mockPanelClient) BulkEnable(_ context.Context, emails []string) (*BulkSetEnableResult, error) {
	cp := append([]string(nil), emails...)
	m.enabledCalls = append(m.enabledCalls, cp)
	return &BulkSetEnableResult{Changed: len(cp)}, nil
}

func TestDailyQuota_GroupAndClientOverrideAndMidnightReenable(t *testing.T) {
	store := openTestStore(t)
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, store.loc)

	// Seed 4 clients:
	// - u1, u2 in "group10" (group limit = 1000 bytes)
	// - vip in "group10" with client override = 0 (unlimited)
	// - manual_off in "group10", already disabled manually by admin
	err := store.ApplyTrafficSnapshot(t0, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "u1", Enable: true, Up: 0, Down: 0, Total: 100000},
			{Email: "u2", Enable: true, Up: 0, Down: 0, Total: 100000},
			{Email: "vip", Enable: true, Up: 0, Down: 0, Total: 100000},
			{Email: "manual_off", Enable: false, Up: 0, Down: 0, Total: 100000},
		},
	}, 60, nil)
	if err != nil {
		t.Fatalf("seed poll: %v", err)
	}
	if err := store.UpsertClientMetadata([]ClientMetaRow{
		{Email: "u1", SubID: "sub-u1", Group: "group10", Enable: true},
		{Email: "u2", SubID: "sub-u2", Group: "group10", Enable: true},
		{Email: "vip", SubID: "sub-vip", Group: "group10", Enable: true},
		{Email: "manual_off", SubID: "sub-man", Group: "group10", Enable: false},
	}); err != nil {
		t.Fatalf("UpsertClientMetadata: %v", err)
	}

	if err := store.UpsertQuotaRule("group", "group10", 1000); err != nil {
		t.Fatalf("UpsertQuotaRule group: %v", err)
	}
	if err := store.UpsertQuotaRule("client", "vip", 0); err != nil {
		t.Fatalf("UpsertQuotaRule client vip: %v", err)
	}

	// Simulate usage: u1=1200 (>=1000), u2=500 (<1000), vip=5000 (unlimited), manual_off=2000 (already disabled)
	t1 := t0.Add(time.Minute)
	if err := store.ApplyTrafficSnapshot(t1, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "u1", Enable: true, Up: 200, Down: 1000, Total: 100000},
			{Email: "u2", Enable: true, Up: 100, Down: 400, Total: 100000},
			{Email: "vip", Enable: true, Up: 1000, Down: 4000, Total: 100000},
			{Email: "manual_off", Enable: false, Up: 1000, Down: 1000, Total: 100000},
		},
	}, 60, nil); err != nil {
		t.Fatalf("usage poll: %v", err)
	}

	panel := &mockPanelClient{}
	// By default daily quota enforcement is OFF until explicitly enabled.
	recOff, err := store.ReconcileDailyQuotas(context.Background(), t1, true, panel)
	if err != nil || len(recOff.Disabled) != 0 || len(panel.disabledCalls) != 0 {
		t.Fatalf("expected daily quota disabled by default, got rec=%+v calls=%+v err=%v", recOff, panel.disabledCalls, err)
	}

	enTrue := true
	if err := store.SetQuotaSettings(&enTrue, nil); err != nil {
		t.Fatalf("SetQuotaSettings enable: %v", err)
	}

	rec1, err := store.ReconcileDailyQuotas(context.Background(), t1, true, panel)
	if err != nil {
		t.Fatalf("ReconcileDailyQuotas 1: %v", err)
	}
	if len(rec1.Disabled) != 1 || rec1.Disabled[0] != "u1" {
		t.Fatalf("expected only u1 disabled, got %+v", rec1)
	}
	if len(panel.disabledCalls) != 1 || len(panel.disabledCalls[0]) != 1 || panel.disabledCalls[0][0] != "u1" {
		t.Fatalf("unexpected BulkDisable calls: %+v", panel.disabledCalls)
	}

	// Next poll on same day shouldn't re-disable u1 again.
	recDup, err := store.ReconcileDailyQuotas(context.Background(), t1.Add(15*time.Second), true, panel)
	if err != nil || len(recDup.Disabled) != 0 {
		t.Fatalf("expected no duplicate disable, got %+v, err=%v", recDup, err)
	}

	// Raising u1's client limit to 2000 same-day auto-reenables u1 immediately.
	if err := store.UpsertQuotaRule("client", "u1", 2000); err != nil {
		t.Fatalf("raise u1 limit: %v", err)
	}
	recRaise, err := store.ReconcileDailyQuotas(context.Background(), t1.Add(30*time.Second), true, panel)
	if err != nil {
		t.Fatalf("ReconcileDailyQuotas after raise: %v", err)
	}
	if len(recRaise.Reenabled) != 1 || recRaise.Reenabled[0] != "u1" {
		t.Fatalf("expected u1 reenabled after raising limit, got %+v", recRaise)
	}

	// Delete u1 override -> back to 1000 group limit -> disabled again; then advance to midnight -> reenabled!
	if err := store.DeleteQuotaRule("client", "u1"); err != nil {
		t.Fatalf("DeleteQuotaRule: %v", err)
	}
	recBack, err := store.ReconcileDailyQuotas(context.Background(), t1.Add(45*time.Second), true, panel)
	if err != nil || len(recBack.Disabled) != 1 || recBack.Disabled[0] != "u1" {
		t.Fatalf("expected u1 disabled again after removing override, got %+v, err=%v", recBack, err)
	}

	nextDay := time.Date(2026, 12, 9, 0, 0, 2, 0, store.loc)
	recMid, err := store.ReconcileDailyQuotas(context.Background(), nextDay, true, panel)
	if err != nil {
		t.Fatalf("ReconcileDailyQuotas midnight: %v", err)
	}
	if len(recMid.Reenabled) != 1 || recMid.Reenabled[0] != "u1" {
		t.Fatalf("expected only u1 reenabled at midnight (not manual_off), got %+v", recMid)
	}
}

func TestSubNoticesAndPublicSubInfoAndWidget(t *testing.T) {
	store := openTestStore(t)
	nowBase := time.Now().In(store.loc)
	now := time.Date(nowBase.Year(), nowBase.Month(), nowBase.Day(), 12, 0, 0, 0, store.loc)

	_ = store.ApplyTrafficSnapshot(now, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 0, Down: 0},
			{Email: "bob", Enable: true, Up: 0, Down: 0},
		},
	}, 60, nil)
	_ = store.ApplyTrafficSnapshot(now.Add(15*time.Second), &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "alice", Enable: true, Up: 100, Down: 400},
			{Email: "bob", Enable: true, Up: 50, Down: 50},
		},
	}, 60, nil)
	_ = store.UpsertClientMetadata([]ClientMetaRow{
		{Email: "alice", SubID: "sub-alice-1", Group: "vip10", Enable: true},
		{Email: "bob", SubID: "sub-bob-2", Group: "other", Enable: true},
	})
	enTrue := true
	_ = store.SetQuotaSettings(&enTrue, nil)
	_ = store.UpsertQuotaRule("group", "vip10", 2000)

	cfg := &Config{
		BasePath:          "/mon",
		AuthToken:         "secret",
		BucketSeconds:     60,
		DailyQuotaEnabled: true,
		Location:          store.loc,
	}
	handler := NewServer(cfg, store).Handler()

	// Create a global notice and a vip10-only group notice via authenticated API.
	postAuthed := func(path string, payload any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s failed: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec
	}

	postAuthed("/mon/api/notices/upsert", map[string]any{
		"scopeType": "global",
		"title":     "系统公告",
		"content":   "全站通知内容",
		"enabled":   true,
	})
	postAuthed("/mon/api/notices/upsert", map[string]any{
		"scopeType": "group",
		"scopeKey":  "vip10",
		"title":     "VIP10 通知",
		"content":   "每月20号重置100GB",
		"enabled":   true,
		"pinned":    false,
	})
	recMulti := postAuthed("/mon/api/notices/upsert", map[string]any{
		"scopeType": "group",
		"scopeKey":  "vip10",
		"title":     "VIP10 维护公告",
		"content":   "新增日本/新加坡节点，请更新订阅",
		"enabled":   true,
	})
	recClient := postAuthed("/mon/api/notices/upsert", map[string]any{
		"scopeType": "client",
		"scopeKey":  "alice",
		"title":     "个人专属通知",
		"content":   "仅供 alice 可见",
		"enabled":   true,
	})
	var noticeResp struct {
		Notices []SubNoticeRow `json:"notices"`
	}
	if err := json.Unmarshal(recClient.Body.Bytes(), &noticeResp); err != nil {
		t.Fatalf("decode notice upsert resp: %v", err)
	}
	_ = recMulti
	if len(noticeResp.Notices) != 4 {
		t.Fatalf("expected 4 separate notices (1 global + 2 vip10 + 1 client), got %d (%+v)", len(noticeResp.Notices), noticeResp.Notices)
	}

	// Public sub-info for alice (no auth needed) returns global + 2 vip10 + 1 client notices and daily quota,
	// ordered global -> group -> client by sortOrder, and NEVER exposes group name or internal scope in JSON.
	req := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-alice-1", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("public sub-info alice code=%d body=%s", rec.Code, rec.Body.String())
	}
	rawAliceJSON := rec.Body.Bytes()
	if bytes.Contains(rawAliceJSON, []byte(`"group"`)) || bytes.Contains(rawAliceJSON, []byte(`"scope"`)) || bytes.Contains(rawAliceJSON, []byte(`vip10`)) || bytes.Contains(rawAliceJSON, []byte(`"pinned"`)) {
		t.Fatalf("public sub-info must not leak internal group/scope/pinned: %s", string(rawAliceJSON))
	}
	var aliceInfo PublicSubInfoResponse
	if err := json.Unmarshal(rawAliceJSON, &aliceInfo); err != nil {
		t.Fatalf("decode alice sub-info: %v", err)
	}
	// Daily quota display on subscription page is OFF by default.
	if !aliceInfo.Found || aliceInfo.TodayBytes != 0 || aliceInfo.DailyLimitBytes != 0 || aliceInfo.PausedByDailyQuota || len(aliceInfo.Notices) != 4 {
		t.Fatalf("expected daily quota hidden by default on public sub-info, got: %+v", aliceInfo)
	}

	// Explicitly enabling showDailyOnSub surfaces daily usage & limit on public sub-info.
	showSubTrue := true
	_ = store.SetQuotaSettings(nil, nil, nil, &showSubTrue)
	reqShow := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-alice-1", nil)
	recShow := httptest.NewRecorder()
	handler.ServeHTTP(recShow, reqShow)
	var aliceShown PublicSubInfoResponse
	if err := json.Unmarshal(recShow.Body.Bytes(), &aliceShown); err != nil {
		t.Fatalf("decode shown sub-info: %v", err)
	}
	if aliceShown.TodayBytes != 500 || aliceShown.DailyLimitBytes != 2000 {
		t.Fatalf("unexpected shown alice sub-info: %+v", aliceShown)
	}
	// Global comes first, followed by group notices in creation/sortOrder, followed by client notice.
	if aliceInfo.Notices[0].Title != "系统公告" || aliceInfo.Notices[1].Title != "VIP10 通知" || aliceInfo.Notices[2].Title != "VIP10 维护公告" || aliceInfo.Notices[3].Title != "个人专属通知" {
		t.Fatalf("unexpected notice ordering: %+v", aliceInfo.Notices)
	}

	var vip10IDs []int64
	for _, n := range noticeResp.Notices {
		if n.ScopeType == "group" && n.ScopeKey == "vip10" {
			vip10IDs = append(vip10IDs, n.ID)
		}
	}
	if len(vip10IDs) != 2 {
		t.Fatalf("expected 2 vip10 ids, got %v", vip10IDs)
	}

	// Disabling then re-enabling the first vip10 notice must NOT change its position.
	postAuthed("/mon/api/notices/upsert", map[string]any{
		"id":        vip10IDs[0],
		"scopeType": "group",
		"scopeKey":  "vip10",
		"title":     "VIP10 通知",
		"content":   "每月20号重置100GB",
		"enabled":   false,
	})
	recReenable := postAuthed("/mon/api/notices/upsert", map[string]any{
		"id":        vip10IDs[0],
		"scopeType": "group",
		"scopeKey":  "vip10",
		"title":     "VIP10 通知",
		"content":   "每月20号重置100GB",
		"enabled":   true,
	})
	var afterToggle struct {
		Notices []SubNoticeRow `json:"notices"`
	}
	_ = json.Unmarshal(recReenable.Body.Bytes(), &afterToggle)
	if len(afterToggle.Notices) != 4 || afterToggle.Notices[1].ID != vip10IDs[0] || afterToggle.Notices[2].ID != vip10IDs[1] {
		t.Fatalf("disable+reenable must preserve order, got %+v", afterToggle.Notices)
	}

	// Reordering within group immediately syncs to public sub-info.
	postAuthed("/mon/api/notices/reorder", map[string]any{
		"ids": []int64{vip10IDs[1], vip10IDs[0]},
	})
	reqReordered := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-alice-1", nil)
	recReordered := httptest.NewRecorder()
	handler.ServeHTTP(recReordered, reqReordered)
	var aliceReordered PublicSubInfoResponse
	_ = json.Unmarshal(recReordered.Body.Bytes(), &aliceReordered)
	if len(aliceReordered.Notices) != 4 || aliceReordered.Notices[1].ID != vip10IDs[1] || aliceReordered.Notices[2].ID != vip10IDs[0] {
		t.Fatalf("expected public sub-info to reflect dragged order [%d, %d], got %+v", vip10IDs[1], vip10IDs[0], aliceReordered.Notices)
	}

	// Edit one notice by id and delete the other vip10 notice by id.
	postAuthed("/mon/api/notices/upsert", map[string]any{
		"id":        vip10IDs[1],
		"scopeType": "group",
		"scopeKey":  "vip10",
		"title":     "VIP10 通知（已修改）",
		"content":   "每月20号00:00重置",
		"enabled":   true,
	})
	postAuthed("/mon/api/notices/delete", map[string]any{
		"id": vip10IDs[0],
	})

	reqAfter := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-alice-1", nil)
	recAfter := httptest.NewRecorder()
	handler.ServeHTTP(recAfter, reqAfter)
	var aliceAfter PublicSubInfoResponse
	if err := json.Unmarshal(recAfter.Body.Bytes(), &aliceAfter); err != nil {
		t.Fatalf("decode alice after edit/delete: %v", err)
	}
	if len(aliceAfter.Notices) != 3 {
		t.Fatalf("expected 3 notices after deleting one vip10 notice by id, got %+v", aliceAfter.Notices)
	}

	// Batch create notice for two groups at once via scopeKeys.
	recBatch := postAuthed("/mon/api/notices/upsert", map[string]any{
		"scopeType": "group",
		"scopeKeys": []string{"vip10", "other"},
		"title":     "批量双组通知",
		"content":   "同时发给 vip10 和 other",
		"enabled":   true,
	})
	var batchResp struct {
		Notices      []SubNoticeRow `json:"notices"`
		CreatedCount int            `json:"createdCount"`
	}
	if err := json.Unmarshal(recBatch.Body.Bytes(), &batchResp); err != nil {
		t.Fatalf("decode batch notice resp: %v", err)
	}
	if batchResp.CreatedCount != 2 {
		t.Fatalf("expected createdCount=2 for 2 groups, got %d", batchResp.CreatedCount)
	}

	// Public sub-info for bob (in group "other") gets global + other's batch notice, not vip10 or alice's client notice.
	req2 := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-bob-2", nil)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	var bobInfo PublicSubInfoResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &bobInfo); err != nil {
		t.Fatalf("decode bob sub-info: %v", err)
	}
	if !bobInfo.Found || len(bobInfo.Notices) != 2 || bobInfo.Notices[0].Title != "系统公告" || bobInfo.Notices[1].Title != "批量双组通知" {
		t.Fatalf("unexpected bob sub-info: %+v", bobInfo)
	}

	// Public widget JS is served without auth, forbids stale caching, and contains no scope tags.
	reqW := httptest.NewRequest(http.MethodGet, "/mon/sub-widget.js", nil)
	recW := httptest.NewRecorder()
	handler.ServeHTTP(recW, reqW)
	if recW.Code != http.StatusOK || !strings.Contains(recW.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("unexpected widget response: code=%d ct=%q", recW.Code, recW.Header().Get("Content-Type"))
	}
	if !strings.Contains(recW.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected Cache-Control no-store on sub-widget.js, got %q", recW.Header().Get("Cache-Control"))
	}
	if bytes.Contains(recW.Body.Bytes(), []byte("系统公告")) || bytes.Contains(recW.Body.Bytes(), []byte("分组通知")) || bytes.Contains(recW.Body.Bytes(), []byte("置顶")) {
		t.Fatalf("sub-widget.js must not contain removed scope/pinned badges")
	}
}

type mockMultiplierPanel struct {
	updates []struct {
		email string
		up    int64
		down  int64
	}
}

func (m *mockMultiplierPanel) UpdateClientTraffic(_ context.Context, email string, upload, download int64) error {
	m.updates = append(m.updates, struct {
		email string
		up    int64
		down  int64
	}{email: email, up: upload, down: download})
	return nil
}

func TestTrafficMultiplier_ThresholdDualLedgerAndReset(t *testing.T) {
	store := openTestStore(t)
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, store.loc)
	const U int64 = 1000

	_ = store.ApplyTrafficSnapshot(t0, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "u1", Enable: true, Up: 0, Down: 0, Total: 100000 * U},
			{Email: "u2", Enable: true, Up: 0, Down: 0, Total: 100000 * U},
			{Email: "u3", Enable: true, Up: 0, Down: 0, Total: 100000 * U},
		},
	}, 60, nil)
	_ = store.UpsertClientMetadata([]ClientMetaRow{
		{Email: "u1", SubID: "s1", Group: "vip", Enable: true},
		{Email: "u2", SubID: "s2", Group: "vip", Enable: true},
		{Email: "u3", SubID: "s3", Group: "other", Enable: true},
	})

	enTrue := true
	step := 2000 * U // >= 1 MiB minimum clamp
	idle := int64(30)
	if err := store.SetMultiplierSettings(&enTrue, nil, nil, nil, &step, &idle); err != nil {
		t.Fatalf("SetMultiplierSettings: %v", err)
	}
	if err := store.UpsertMultiplierRule("group", "vip", 1.25, 4000*U, 0); err != nil {
		t.Fatalf("UpsertMultiplierRule group: %v", err)
	}
	if err := store.UpsertMultiplierRule("client", "u2", 1.0, 0, 0); err != nil {
		t.Fatalf("UpsertMultiplierRule u2: %v", err)
	}
	if err := store.UpsertMultiplierRule("client", "u3", 1.3, 0, 0); err != nil {
		t.Fatalf("UpsertMultiplierRule u3: %v", err)
	}

	panel := &mockMultiplierPanel{}

	// Poll 1:
	// - u1: total 3000*U < 4000*U threshold -> no pending
	// - u2: exempt 1.0 -> no pending
	// - u3: 1.3x -> extraUp=300*U, extraDown=3000*U (total pending 3300*U >= 2000*U step -> flushes immediately)
	t1 := t0.Add(15 * time.Second)
	snap1 := &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "u1", Enable: true, Up: 1000 * U, Down: 2000 * U, Total: 100000 * U},
			{Email: "u2", Enable: true, Up: 1000 * U, Down: 4000 * U, Total: 100000 * U},
			{Email: "u3", Enable: true, Up: 1000 * U, Down: 10000 * U, Total: 100000 * U},
		},
	}
	if err := store.ApplyTrafficSnapshot(t1, snap1, 60, nil); err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	fl1, err := store.ReconcileMultipliers(context.Background(), t1, true, snap1, panel, false)
	if err != nil {
		t.Fatalf("ReconcileMultipliers 1: %v", err)
	}
	if len(fl1.Flushed) != 1 || fl1.Flushed[0] != "u3" {
		t.Fatalf("expected only u3 flushed, got %+v", fl1)
	}
	if len(panel.updates) != 1 || panel.updates[0].email != "u3" || panel.updates[0].up != 1300*U || panel.updates[0].down != 13000*U {
		t.Fatalf("unexpected u3 updateTraffic payload: %+v", panel.updates)
	}

	// Poll 2:
	// - u1 crosses 4000*U threshold (3000*U -> 7000*U, delta 4000*U, eligible fraction = 3000/4000 = 0.75, factor = 0.25*0.75 = 0.1875)
	//   extraUp = 187500, extraDown = 562500, pending=750000 (< 2000*U step)
	// - u3 reports panel (1300*U+200*U=1500*U, 13000*U+1000*U=14000*U) -> MUST NOT double-count previously injected (300*U, 3000*U)!
	//   real delta = (200*U, 1000*U), pending = (60*U, 300*U), total=360*U (< 2000*U step)
	t2 := t0.Add(30 * time.Second)
	snap2 := &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "u1", Enable: true, Up: 2000 * U, Down: 5000 * U, Total: 100000 * U},
			{Email: "u2", Enable: true, Up: 1000 * U, Down: 4000 * U, Total: 100000 * U},
			{Email: "u3", Enable: true, Up: 1500 * U, Down: 14000 * U, Total: 100000 * U},
		},
	}
	if err := store.ApplyTrafficSnapshot(t2, snap2, 60, nil); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	fl2, err := store.ReconcileMultipliers(context.Background(), t2, true, snap2, panel, false)
	if err != nil {
		t.Fatalf("ReconcileMultipliers 2: %v", err)
	}
	if len(fl2.Flushed) != 0 {
		t.Fatalf("expected 0 flushed before step/idle, got %+v", fl2)
	}

	// Idle flush after 35s of inactivity flushes both u1 and u3 leftovers cleanly.
	flIdle, err := store.ReconcileMultipliers(context.Background(), t2.Add(35*time.Second), true, snap2, panel, false)
	if err != nil {
		t.Fatalf("ReconcileMultipliers idle: %v", err)
	}
	if len(flIdle.Flushed) != 2 || flIdle.Flushed[0] != "u1" || flIdle.Flushed[1] != "u3" {
		t.Fatalf("expected u1 and u3 idle flushed, got %+v", flIdle)
	}
	if panel.updates[1].email != "u1" || panel.updates[1].up != 2000*U+187500 || panel.updates[1].down != 5000*U+562500 {
		t.Fatalf("unexpected u1 idle update: %+v", panel.updates[1])
	}
	if panel.updates[2].email != "u3" || panel.updates[2].up != 1560*U || panel.updates[2].down != 14300*U {
		t.Fatalf("unexpected u3 idle update: %+v", panel.updates[2])
	}

	// Verify real vs multiplied ledgers in GetClientDetail.
	d1, err := store.GetClientDetail("u1")
	if err != nil {
		t.Fatalf("GetClientDetail u1: %v", err)
	}
	if d1.CycleRealUp != 2000*U || d1.CycleRealDown != 5000*U || d1.CurrentUp != 2000*U+187500 || d1.CurrentDown != 5000*U+562500 || d1.CycleInjectedUp != 187500 || d1.CycleInjectedDown != 562500 || !d1.MultiplierActive {
		t.Fatalf("unexpected u1 dual ledger: %+v", d1)
	}
	d3, err := store.GetClientDetail("u3")
	if err != nil {
		t.Fatalf("GetClientDetail u3: %v", err)
	}
	if d3.TotalUp != 1200*U || d3.TotalDown != 11000*U || d3.CycleRealUp != 1200*U || d3.CycleRealDown != 11000*U || d3.CurrentUp != 1560*U || d3.CurrentDown != 14300*U || d3.CycleInjectedUp != 360*U || d3.CycleInjectedDown != 3300*U {
		t.Fatalf("unexpected u3 dual ledger (must not double count): %+v", d3)
	}

	// Overview totals must keep 100% pure real traffic while reporting cycleInjected separately.
	ov, err := store.GetOverview("2026-12-08", 30)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if ov.TodayUp != 4200*U || ov.TodayDown != 20000*U || ov.TotalUp != 4200*U || ov.TotalDown != 20000*U {
		t.Fatalf("overview real totals polluted: today=(%d,%d) total=(%d,%d)", ov.TodayUp, ov.TodayDown, ov.TotalUp, ov.TotalDown)
	}
	if ov.CycleInjectedUp != 547500 || ov.CycleInjectedDown != 3862500 {
		t.Fatalf("unexpected overview cycleInjected: (%d,%d)", ov.CycleInjectedUp, ov.CycleInjectedDown)
	}

	// Poll 3: Reset u3 (ResetCount=1, counters drop) -> clears cycle real/injected/pending, keeps historical totals!
	t3 := t2.Add(50 * time.Second)
	snap3 := &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "u1", Enable: true, Up: 2000*U + 187500, Down: 5000*U + 562500, Total: 100000 * U},
			{Email: "u2", Enable: true, Up: 1000 * U, Down: 4000 * U, Total: 100000 * U},
			{Email: "u3", Enable: true, Up: 100 * U, Down: 200 * U, ResetCount: 1, Total: 100000 * U},
		},
	}
	if err := store.ApplyTrafficSnapshot(t3, snap3, 60, nil); err != nil {
		t.Fatalf("poll 3 reset: %v", err)
	}
	d3AfterReset, err := store.GetClientDetail("u3")
	if err != nil {
		t.Fatalf("GetClientDetail u3 after reset: %v", err)
	}
	if d3AfterReset.CycleRealUp != 100*U || d3AfterReset.CycleRealDown != 200*U || d3AfterReset.CycleInjectedUp != 0 || d3AfterReset.CycleInjectedDown != 0 {
		t.Fatalf("expected reset cycle counters for u3, got %+v", d3AfterReset)
	}
	if d3AfterReset.TotalUp != 1300*U || d3AfterReset.TotalDown != 11200*U || d3AfterReset.TotalInjectedUp != 360*U || d3AfterReset.TotalInjectedDown != 3300*U {
		t.Fatalf("expected historical totals preserved across reset for u3, got %+v", d3AfterReset)
	}
}

func TestMultiplierHTTPAPIAndPublicIsolation(t *testing.T) {
	store := openTestStore(t)
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, store.loc)
	_ = store.ApplyTrafficSnapshot(now, &TrafficSnapshot{
		Clients: []ClientTrafficRow{{Email: "alice", Enable: true, Up: 100, Down: 200, Total: 10000}},
	}, 60, nil)
	_ = store.UpsertClientMetadata([]ClientMetaRow{
		{Email: "alice", SubID: "sub-alice-mult", Group: "vip", Enable: true},
	})

	cfg := &Config{
		BasePath:                 "/mon",
		AuthToken:                "secret",
		BucketSeconds:            60,
		TrafficMultiplierEnabled: true,
		Location:                 store.loc,
	}
	handler := NewServer(cfg, store).Handler()

	postAuthed := func(path string, payload any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s failed: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec
	}

	postAuthed("/mon/api/multiplier/settings", map[string]any{
		"enabled":        true,
		"flushStepBytes": 10 * 1024 * 1024,
	})
	postAuthed("/mon/api/multiplier/rule", map[string]any{
		"scopeType":     "group",
		"scopeKeys":     []string{"vip"},
		"multiplier":    1.2,
		"minCycleBytes": 1000,
	})
	postAuthed("/mon/api/multiplier/rule", map[string]any{
		"scopeType":  "client",
		"scopeKey":   "alice",
		"multiplier": 1.3,
	})

	reqCfg := httptest.NewRequest(http.MethodGet, "/mon/api/multiplier/config", nil)
	reqCfg.Header.Set("Authorization", "Bearer secret")
	recCfg := httptest.NewRecorder()
	handler.ServeHTTP(recCfg, reqCfg)
	if recCfg.Code != http.StatusOK {
		t.Fatalf("GET /api/multiplier/config status=%d", recCfg.Code)
	}
	var mCfg MultiplierConfigResponse
	if err := json.Unmarshal(recCfg.Body.Bytes(), &mCfg); err != nil {
		t.Fatalf("decode multiplier config: %v", err)
	}
	if !mCfg.Enabled || len(mCfg.GroupRules) != 1 || len(mCfg.ClientRules) != 1 || mCfg.ClientRules[0].Multiplier != 1.3 {
		t.Fatalf("unexpected multiplier config: %+v", mCfg)
	}

	// Public sub-info must NEVER expose multiplier settings.
	reqPub := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-alice-mult", nil)
	recPub := httptest.NewRecorder()
	handler.ServeHTTP(recPub, reqPub)
	if recPub.Code != http.StatusOK {
		t.Fatalf("public sub-info status=%d", recPub.Code)
	}
	if bytes.Contains(recPub.Body.Bytes(), []byte("multiplier")) || bytes.Contains(recPub.Body.Bytes(), []byte("vip")) {
		t.Fatalf("public sub-info leaked internal multiplier/group info: %s", recPub.Body.String())
	}

	postAuthed("/mon/api/multiplier/rule/delete", map[string]any{
		"scopeType": "client",
		"scopeKey":  "alice",
	})
	postAuthed("/mon/api/multiplier/clear-pending", map[string]any{
		"email": "*",
	})
}

func TestCoalesceDuplicateClientEmailsAndDiagnostics(t *testing.T) {
	store := openTestStore(t)
	t0 := time.Date(2026, 12, 9, 0, 10, 0, 0, store.loc)

	// Simulate two inbound entries reporting the same email "me" in one snapshot.
	snap0 := &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "me", InboundID: 1, Enable: true, Up: 100, Down: 200, Total: 1000},
			{Email: "me", InboundID: 2, Enable: true, Up: 50, Down: 150, Total: 500},
		},
	}
	if err := store.ApplyTrafficSnapshot(t0, snap0, 60, nil); err != nil {
		t.Fatalf("poll 0: %v", err)
	}
	_ = store.UpsertClientMetadata([]ClientMetaRow{
		{Email: "me", SubID: "sub-me", Group: "me", Enable: true},
	})

	enTrue := true
	_ = store.SetQuotaSettings(&enTrue, nil)
	_ = store.UpsertQuotaRule("group", "me", 1000)

	// Next poll adds 400 up + 800 down across the two rows -> total today = 1200 >= 1000 limit!
	t1 := t0.Add(15 * time.Second)
	snap1 := &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "me", InboundID: 1, Enable: true, Up: 400, Down: 800, Total: 1000},
			{Email: "me", InboundID: 2, Enable: true, Up: 150, Down: 350, Total: 500},
		},
	}
	if err := store.ApplyTrafficSnapshot(t1, snap1, 60, nil); err != nil {
		t.Fatalf("poll 1: %v", err)
	}

	panel := &mockPanelClient{}
	rec, err := store.ReconcileDailyQuotas(context.Background(), t1, true, panel)
	if err != nil {
		t.Fatalf("ReconcileDailyQuotas: %v", err)
	}
	if len(rec.Disabled) != 1 || rec.Disabled[0] != "me" {
		t.Fatalf("expected coalesced 'me' to be disabled, got %+v", rec)
	}

	qCfg, err := store.GetQuotaConfig(true)
	if err != nil {
		t.Fatalf("GetQuotaConfig: %v", err)
	}
	if qCfg.LastReconcileAt == 0 || !strings.Contains(qCfg.LastReconcileSummary, "me") {
		t.Fatalf("expected diagnostic summary mentioning me, got %+v", qCfg)
	}

	mCfg, err := store.GetMultiplierConfig(true)
	if err != nil {
		t.Fatalf("GetMultiplierConfig: %v", err)
	}
	if mCfg.FlushStepBytes != 5*1024*1024 || mCfg.IdleFlushSeconds != 15 {
		t.Fatalf("expected default step=5MB idle=15s, got step=%d idle=%d", mCfg.FlushStepBytes, mCfg.IdleFlushSeconds)
	}
}

func TestDailyQuotaMultiplierLinkageAndCrossMidnight(t *testing.T) {
	store := openTestStore(t)
	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, store.loc)

	_ = store.ApplyTrafficSnapshot(t0, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "u2x", Enable: true, Up: 0, Down: 0, Total: 100000},
		},
	}, 60, nil)
	_ = store.UpsertClientMetadata([]ClientMetaRow{
		{Email: "u2x", SubID: "sub-u2x", Group: "g2x", Enable: true},
	})

	enTrue := true
	_ = store.SetMultiplierSettings(&enTrue, nil, nil, nil, nil, nil)
	_ = store.UpsertMultiplierRule("client", "u2x", 2.0, 0, 0)
	_ = store.SetQuotaSettings(&enTrue, nil)
	_ = store.UpsertQuotaRule("client", "u2x", 1000)

	// 200 up + 300 down = 500 real bytes -> at 2.0x multiplier, billed daily usage = 1000 >= 1000 limit!
	t1 := t0.Add(5 * time.Second)
	_ = store.ApplyTrafficSnapshot(t1, &TrafficSnapshot{
		Clients: []ClientTrafficRow{
			{Email: "u2x", Enable: true, Up: 200, Down: 300, Total: 100000},
		},
	}, 60, nil)

	panel := &mockPanelClient{}
	rec, err := store.ReconcileDailyQuotas(context.Background(), t1, true, panel)
	if err != nil {
		t.Fatalf("ReconcileDailyQuotas linked: %v", err)
	}
	if len(rec.Disabled) != 1 || rec.Disabled[0] != "u2x" {
		t.Fatalf("expected u2x disabled at 500 real bytes under 2x linkage, got %+v", rec)
	}

	// Dashboard TodayUp/TodayDown must remain 100% real (500), while TodayBilledUp+Down == 1000.
	ov, err := store.GetOverview("2026-12-09", 30)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if ov.TodayUp != 200 || ov.TodayDown != 300 || !ov.DailyQuotaIncludeMultiplier || ov.DailyQuotaShowOnSub {
		t.Fatalf("unexpected overview real totals/flags: %+v", ov)
	}
	if len(ov.Clients) != 1 || (ov.Clients[0].TodayBilledUp+ov.Clients[0].TodayBilledDown) != 1000 {
		t.Fatalf("unexpected billed daily totals: %+v", ov.Clients)
	}

	// When includeMultiplier is toggled false, 500 real < 1000 limit re-enables u2x.
	incFalse := false
	_ = store.SetQuotaSettings(nil, nil, &incFalse, nil)
	recUnlink, err := store.ReconcileDailyQuotas(context.Background(), t1.Add(5*time.Second), true, panel)
	if err != nil || len(recUnlink.Reenabled) != 1 || recUnlink.Reenabled[0] != "u2x" {
		t.Fatalf("expected u2x reenabled when unlinked (500 < 1000), got %+v, err=%v", recUnlink, err)
	}

	// Re-enable linkage -> disabled again; next day midnight re-enables even with pending multiplier flush.
	incTrue := true
	_ = store.SetQuotaSettings(nil, nil, &incTrue, nil)
	recRelink, err := store.ReconcileDailyQuotas(context.Background(), t1.Add(10*time.Second), true, panel)
	if err != nil || len(recRelink.Disabled) != 1 {
		t.Fatalf("expected u2x disabled again when re-linked, got %+v, err=%v", recRelink, err)
	}
	nextDay := time.Date(2026, 12, 10, 0, 0, 2, 0, store.loc)
	recMid, err := store.ReconcileDailyQuotas(context.Background(), nextDay, true, panel)
	if err != nil || len(recMid.Reenabled) != 1 || recMid.Reenabled[0] != "u2x" {
		t.Fatalf("expected u2x reenabled next midnight, got %+v, err=%v", recMid, err)
	}
}

func TestPublicSubInfoRateLimit(t *testing.T) {
	store := openTestStore(t)
	now := time.Now().In(store.loc)
	_ = store.ApplyTrafficSnapshot(now, &TrafficSnapshot{
		Clients: []ClientTrafficRow{{Email: "alice", Enable: true, Up: 100, Down: 200}},
	}, 60, nil)
	_ = store.UpsertClientMetadata([]ClientMetaRow{
		{Email: "alice", SubID: "sub-alice-rl", Group: "vip", Enable: true},
	})

	cfg := &Config{
		BasePath:               "/mon",
		BucketSeconds:          60,
		DailyQuotaEnabled:      true,
		SubInfoCooldownSeconds: 10,
		Location:               store.loc,
	}
	handler := NewServer(cfg, store).Handler()

	// First request from 1.2.3.4 succeeds and advertises cooldownSeconds.
	r1 := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-alice-rl", nil)
	r1.Header.Set("X-Real-IP", "1.2.3.4")
	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, r1)
	if w1.Code != http.StatusOK {
		t.Fatalf("first public sub-info failed: %d %s", w1.Code, w1.Body.String())
	}
	var p1 PublicSubInfoResponse
	_ = json.Unmarshal(w1.Body.Bytes(), &p1)
	if p1.CooldownSeconds != 10 {
		t.Fatalf("expected cooldownSeconds=10, got %d", p1.CooldownSeconds)
	}

	// Second immediate request from same IP & subId returns 429 with Retry-After.
	r2 := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-alice-rl", nil)
	r2.Header.Set("X-Real-IP", "1.2.3.4")
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, r2)
	if w2.Code != http.StatusTooManyRequests || w2.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 + Retry-After on rapid repeat, got code=%d headers=%v", w2.Code, w2.Header())
	}

	// Different IP is still allowed.
	r3 := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=sub-alice-rl", nil)
	r3.Header.Set("X-Real-IP", "5.6.7.8")
	w3 := httptest.NewRecorder()
	handler.ServeHTTP(w3, r3)
	if w3.Code != http.StatusOK {
		t.Fatalf("different IP should succeed, got %d", w3.Code)
	}

	// Scanning >12 distinct subIds from one IP within cooldown triggers 429 burst block.
	for i := 0; i < 12; i++ {
		rs := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=scan-"+string(rune('a'+i)), nil)
		rs.Header.Set("X-Real-IP", "9.9.9.9")
		ws := httptest.NewRecorder()
		handler.ServeHTTP(ws, rs)
		if ws.Code != http.StatusOK {
			t.Fatalf("burst slot %d failed unexpectedly: %d", i, ws.Code)
		}
	}
	rb := httptest.NewRequest(http.MethodGet, "/mon/api/public/sub-info?subId=scan-extra", nil)
	rb.Header.Set("X-Real-IP", "9.9.9.9")
	wb := httptest.NewRecorder()
	handler.ServeHTTP(wb, rb)
	if wb.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 13th scan request from same IP, got %d", wb.Code)
	}
}


func TestVPSCycleBoundsAndCalculation(t *testing.T) {
	store := openTestStore(t) // store.loc is UTC+8

	// Verify cycle bounds for resetDay=22 in UTC+0 when now is 2026-12-25 12:00 UTC+8 (04:00 UTC).
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, store.loc)
	start, end := calcVPSCycleBounds(now, 22, time.UTC)
	if start.UTC().Format("2006-01-02 15:04") != "2026-12-22 00:00" {
		t.Fatalf("unexpected cycle start: %s", start.UTC())
	}
	if end.UTC().Format("2006-01-02 15:04") != "2027-01-22 00:00" {
		t.Fatalf("unexpected cycle end: %s", end.UTC())
	}

	// Verify month-end clamping (resetDay=31 in Feb 2026 -> Feb 28).
	febNow := time.Date(2026, 2, 15, 10, 0, 0, 0, time.UTC)
	fStart, fEnd := calcVPSCycleBounds(febNow, 31, time.UTC)
	if fStart.UTC().Format("2006-01-02") != "2026-01-31" || fEnd.UTC().Format("2006-01-02") != "2026-02-28" {
		t.Fatalf("unexpected Feb clamp bounds: %s .. %s", fStart.UTC(), fEnd.UTC())
	}

	// Configure VPS quota: 100 GiB, reset day 22 UTC+0, both directions.
	enabled := true
	totalBytes := int64(100) << 30
	resetDay := 22
	resetTZ := "UTC"
	dir := "both"
	if err := store.SetVPSQuotaConfig(&enabled, &totalBytes, &resetDay, &resetTZ, &dir); err != nil {
		t.Fatalf("SetVPSQuotaConfig: %v", err)
	}

	// Boundary day (2026-12-22 UTC+8):
	// 06:00 CST (before 08:00 CST / 00:00 UTC reset): 1 GiB up, 2 GiB down -> should NOT count in new cycle.
	// 10:00 CST (after 08:00 CST / 00:00 UTC reset): 3 GiB up, 4 GiB down -> SHOULD count in new cycle.
	// 2026-12-23 CST: 5 GiB up, 10 GiB down -> SHOULD count in new cycle.
	beforeResetTS := time.Date(2026, 12, 22, 6, 0, 0, 0, store.loc).Unix()
	afterResetTS := time.Date(2026, 12, 22, 10, 0, 0, 0, store.loc).Unix()
	_, _ = store.db.Exec(`INSERT INTO speed_buckets (bucket_ts, email, up_bytes, down_bytes) VALUES (?, 'alice', ?, ?)`,
		beforeResetTS, int64(1)<<30, int64(2)<<30)
	_, _ = store.db.Exec(`INSERT INTO speed_buckets (bucket_ts, email, up_bytes, down_bytes) VALUES (?, 'alice', ?, ?)`,
		afterResetTS, int64(3)<<30, int64(4)<<30)
	_, _ = store.db.Exec(`INSERT INTO daily_traffic (date, email, up, down, billed_up, billed_down, updated_at) VALUES ('2026-12-22', 'alice', ?, ?, ?, ?, ?)`,
		int64(4)<<30, int64(6)<<30, int64(8)<<30, int64(12)<<30, afterResetTS)
	_, _ = store.db.Exec(`INSERT INTO daily_traffic (date, email, up, down, billed_up, billed_down, updated_at) VALUES ('2026-12-23', 'alice', ?, ?, ?, ?, ?)`,
		int64(5)<<30, int64(10)<<30, int64(5)<<30, int64(10)<<30, now.Unix())

	st, err := store.GetVPSCycleStatus(now)
	if err != nil {
		t.Fatalf("GetVPSCycleStatus: %v", err)
	}
	if st.PrecisionMode != "exact" {
		t.Fatalf("expected precisionMode=exact, got %q", st.PrecisionMode)
	}
	wantUp := int64(3+5) << 30
	wantDown := int64(4+10) << 30
	if st.UsedUp != wantUp || st.UsedDown != wantDown || st.UsedBytes != wantUp+wantDown {
		t.Fatalf("unexpected cycle usage: up=%d down=%d used=%d (want up=%d down=%d)",
			st.UsedUp, st.UsedDown, st.UsedBytes, wantUp, wantDown)
	}
	if st.RemainingBytes != totalBytes-(wantUp+wantDown) {
		t.Fatalf("unexpected remaining: %d", st.RemainingBytes)
	}
	if st.EstDaysLeft <= 0 {
		t.Fatalf("expected positive EstDaysLeft, got %v", st.EstDaysLeft)
	}
}

func TestFullHistoryDailyTrendAndBilledTraffic(t *testing.T) {
	store := openTestStore(t)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, store.loc)

	// Insert 120 days of daily_traffic with billed > real to verify days=0 returns all >90 days and billed totals.
	for i := 0; i < 120; i++ {
		dt := now.AddDate(0, 0, -i).Format("2006-01-02")
		_, err := store.db.Exec(`INSERT INTO daily_traffic (date, email, up, down, billed_up, billed_down, updated_at)
			VALUES (?, 'alice', 1000, 2000, 1500, 4000, ?)`, dt, now.Unix())
		if err != nil {
			t.Fatalf("insert day %s: %v", dt, err)
		}
	}
	_, _ = store.db.Exec(`INSERT INTO client_totals (email, total_up, total_down, updated_at) VALUES ('alice', 120000, 240000, ?)`, now.Unix())

	ov, err := store.GetOverview("2026-12-31", 0)
	if err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if len(ov.DailySeries) != 120 {
		t.Fatalf("expected 120 days in full history DailySeries, got %d", len(ov.DailySeries))
	}
	if len(ov.AvailableDates) != 120 {
		t.Fatalf("expected 120 availableDates, got %d", len(ov.AvailableDates))
	}
	last := ov.DailySeries[len(ov.DailySeries)-1]
	if last.Up != 1000 || last.Down != 2000 || last.BilledUp != 1500 || last.BilledDown != 4000 {
		t.Fatalf("unexpected DailySeries billed fields: %+v", last)
	}
	if ov.TodayBilledUp != 1500 || ov.TodayBilledDown != 4000 {
		t.Fatalf("unexpected TodayBilled: up=%d down=%d", ov.TodayBilledUp, ov.TodayBilledDown)
	}

	detail, err := store.GetClientDetail("alice", 60)
	if err != nil {
		t.Fatalf("GetClientDetail: %v", err)
	}
	if len(detail.Daily) != 120 || detail.Daily[0].BilledUp != 1500 || detail.Daily[0].BilledDown != 4000 {
		t.Fatalf("unexpected client detail daily billed: len=%d first=%+v", len(detail.Daily), detail.Daily[0])
	}
}

func TestDomainUnclassifiedTagAndHourlyHeatmap(t *testing.T) {
	store := openTestStore(t)
	ts1 := time.Date(2026, 12, 30, 9, 15, 0, 0, store.loc).Unix()
	ts2 := time.Date(2026, 12, 30, 21, 30, 0, 0, store.loc).Unix()
	ts3 := time.Date(2026, 12, 31, 21, 45, 0, 0, store.loc).Unix()

	hits1 := []DomainHit{
		{Date: "2026-12-30", Email: "alice", Domain: "my-custom-site.example", Outbound: "direct", Proto: "tcp", UnixSec: ts1},
		{Date: "2026-12-30", Email: "alice", Domain: "my-custom-site.example", Outbound: "direct", Proto: "tcp", UnixSec: ts2},
		{Date: "2026-12-30", Email: "alice", Domain: "www.youtube.com", Outbound: "direct", Proto: "tcp", UnixSec: ts2},
	}
	if err := store.RecordDomainHits(hits1); err != nil {
		t.Fatalf("RecordDomainHits 1: %v", err)
	}
	hits2 := []DomainHit{
		{Date: "2026-12-30", Email: "alice", Domain: "my-custom-site.example", Outbound: "direct", Proto: "tcp", UnixSec: ts2 + 60},
		{Date: "2026-12-31", Email: "alice", Domain: "my-custom-site.example", Outbound: "direct", Proto: "tcp", UnixSec: ts3},
	}
	if err := store.RecordDomainHits(hits2); err != nil {
		t.Fatalf("RecordDomainHits 2: %v", err)
	}

	// Verify unclassified tag count and filter.
	allList, err := store.GetClientDomains("alice", "all", "", "", "", false, 100)
	if err != nil {
		t.Fatalf("GetClientDomains all: %v", err)
	}
	if allList.TagCounts["unclassified"] != 4 {
		t.Fatalf("expected unclassified tag count=4, got %d (%+v)", allList.TagCounts["unclassified"], allList.TagCounts)
	}
	unList, err := store.GetClientDomains("alice", "all", "", "", "unclassified", false, 100)
	if err != nil {
		t.Fatalf("GetClientDomains unclassified: %v", err)
	}
	if len(unList.Domains) != 1 || unList.Domains[0].Domain != "my-custom-site.example" {
		t.Fatalf("expected only unclassified domain, got %+v", unList.Domains)
	}

	// Verify single-domain heatmap stats.
	stats, err := store.GetClientDomainStats("alice", "my-custom-site.example")
	if err != nil {
		t.Fatalf("GetClientDomainStats: %v", err)
	}
	if !stats.HasHourlyData || stats.TotalHits != 4 || stats.ActiveDays != 2 {
		t.Fatalf("unexpected domain stats summary: %+v", stats)
	}
	if stats.HourlyTotals[9] != 1 || stats.HourlyTotals[21] != 3 {
		t.Fatalf("unexpected hourly totals: h9=%d h21=%d", stats.HourlyTotals[9], stats.HourlyTotals[21])
	}

	// Verify HTTP endpoints /api/vps-quota and /api/client/domain/stats.
	cfg := &Config{BasePath: "", BucketSeconds: 60, Location: store.loc}
	handler := NewServer(cfg, store).Handler()

	reqBody := bytes.NewBufferString(`{"enabled":true,"totalBytes":536870912000,"resetDay":22,"resetTz":"UTC","trafficDirection":"both"}`)
	postReq := httptest.NewRequest(http.MethodPost, "/api/vps-quota", reqBody)
	postW := httptest.NewRecorder()
	handler.ServeHTTP(postW, postReq)
	if postW.Code != http.StatusOK {
		t.Fatalf("POST /api/vps-quota failed: %d %s", postW.Code, postW.Body.String())
	}
	var vpsResp VPSCycleStatus
	if err := json.Unmarshal(postW.Body.Bytes(), &vpsResp); err != nil || !vpsResp.Config.Enabled || vpsResp.Config.ResetDay != 22 {
		t.Fatalf("unexpected /api/vps-quota response: %+v err=%v", vpsResp, err)
	}

	domReq := httptest.NewRequest(http.MethodGet, "/api/client/domain/stats?email=alice&domain=my-custom-site.example", nil)
	domW := httptest.NewRecorder()
	handler.ServeHTTP(domW, domReq)
	if domW.Code != http.StatusOK {
		t.Fatalf("GET /api/client/domain/stats failed: %d %s", domW.Code, domW.Body.String())
	}
	var domResp DomainDetailStatsResponse
	if err := json.Unmarshal(domW.Body.Bytes(), &domResp); err != nil || domResp.TotalHits != 4 {
		t.Fatalf("unexpected /api/client/domain/stats response: %+v err=%v", domResp, err)
	}
}
