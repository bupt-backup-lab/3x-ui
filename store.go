package main

import (
	"database/sql"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// LogCursor tracks incremental reading position of an access log file.
type LogCursor struct {
	Path   string
	Inode  uint64
	Offset int64
}

// Store persists traffic, speed buckets, IP history, and domain history in SQLite.
type Store struct {
	db  *sql.DB
	loc *time.Location

	mu            sync.RWMutex
	onlineSet     map[string]bool
	lastTrafficAt map[string]int64
	recentIPs     map[string]map[string]int64
	serverStatus  *ServerStatus
	lastPollAt    time.Time
}

// OverviewResponse is returned by GET /api/overview.
type OverviewResponse struct {
	Date            string                `json:"date"`
	ServerNow       int64                 `json:"serverNow"`
	TodayUp         int64                 `json:"todayUp"`
	TodayDown       int64                 `json:"todayDown"`
	TotalUp         int64                 `json:"totalUp"`
	TotalDown       int64                 `json:"totalDown"`
	ActiveClients   int                   `json:"activeClients"`
	OnlineClients   int                   `json:"onlineClients"`
	UniqueIPs       int                   `json:"uniqueIps"`
	UniqueDomains   int                   `json:"uniqueDomains"`
	AvailableDates  []string              `json:"availableDates"`
	AvailableGroups []string              `json:"availableGroups"`
	DailySeries     []DailyTrafficRow     `json:"dailySeries"`
	ServerStatus    *ServerStatus         `json:"serverStatus,omitempty"`
	Clients         []ClientOverviewEntry `json:"clients"`
}

type ClientOverviewEntry struct {
	Email       string `json:"email"`
	Group       string `json:"group"`
	Comment     string `json:"comment"`
	Enabled     bool   `json:"enabled"`
	Online      bool   `json:"online"`
	CurrentUp   int64  `json:"currentUp"`
	CurrentDown int64  `json:"currentDown"`
	QuotaTotal  int64  `json:"quotaTotal"`
	ExpiryTime  int64  `json:"expiryTime"`
	TodayUp     int64  `json:"todayUp"`
	TodayDown   int64  `json:"todayDown"`
	TotalUp     int64  `json:"totalUp"`
	TotalDown   int64  `json:"totalDown"`
	IPCount     int    `json:"ipCount"`
	DomainCount int    `json:"domainCount"`
	LastOnline  int64  `json:"lastOnline"`
}

// ClientBatchSummary is returned by GET /api/clients/batch-summary for Violentmonkey.
type ClientBatchSummary struct {
	Email       string `json:"email"`
	Online      bool   `json:"online"`
	TodayUp     int64  `json:"todayUp"`
	TodayDown   int64  `json:"todayDown"`
	TotalUp     int64  `json:"totalUp"`
	TotalDown   int64  `json:"totalDown"`
	IPCount     int    `json:"ipCount"`
	DomainCount int    `json:"domainCount"`
}

type DailyTrafficRow struct {
	Date string `json:"date"`
	Up   int64  `json:"up"`
	Down int64  `json:"down"`
}

type IPHistoryRow struct {
	IP         string `json:"ip"`
	FirstSeen  int64  `json:"firstSeen"`
	LastSeen   int64  `json:"lastSeen"`
	Hits       int64  `json:"hits"`
	ApproxUp   int64  `json:"approxUp"`
	ApproxDown int64  `json:"approxDown"`
}

type ClientDetailResponse struct {
	Email       string            `json:"email"`
	Group       string            `json:"group"`
	Comment     string            `json:"comment"`
	Enabled     bool              `json:"enabled"`
	Online      bool              `json:"online"`
	CurrentUp   int64             `json:"currentUp"`
	CurrentDown int64             `json:"currentDown"`
	TotalUp     int64             `json:"totalUp"`
	TotalDown   int64             `json:"totalDown"`
	QuotaTotal  int64             `json:"quotaTotal"`
	ExpiryTime  int64             `json:"expiryTime"`
	LastOnline  int64             `json:"lastOnline"`
	Daily       []DailyTrafficRow `json:"daily"`
	IPs         []IPHistoryRow    `json:"ips"`
}

type SpeedPoint struct {
	Timestamp int64   `json:"t"`
	UpBps     float64 `json:"upBps"`
	DownBps   float64 `json:"downBps"`
	UpBytes   int64   `json:"upBytes"`
	DownBytes int64   `json:"downBytes"`
}

type SpeedSeriesResponse struct {
	Email         string       `json:"email"`
	Date          string       `json:"date"`
	BucketSeconds int          `json:"bucketSeconds"`
	DayUp         int64        `json:"dayUp"`
	DayDown       int64        `json:"dayDown"`
	PeakUpBps     float64      `json:"peakUpBps"`
	PeakDownBps   float64      `json:"peakDownBps"`
	Points        []SpeedPoint `json:"points"`
}

type DomainStatRow struct {
	Domain    string `json:"domain"`
	Outbound  string `json:"outbound"`
	Hits      int64  `json:"hits"`
	FirstSeen int64  `json:"firstSeen"`
	LastSeen  int64  `json:"lastSeen"`
}

type DomainListResponse struct {
	Email     string          `json:"email"`
	Date      string          `json:"date"`
	Total     int             `json:"total"`
	TotalHits int64           `json:"totalHits"`
	Domains   []DomainStatRow `json:"domains"`
}

type GlobalSearchIPMatch struct {
	Email     string `json:"email"`
	IP        string `json:"ip"`
	FirstSeen int64  `json:"firstSeen"`
	LastSeen  int64  `json:"lastSeen"`
	Hits      int64  `json:"hits"`
}

type GlobalSearchDomainMatch struct {
	Email    string `json:"email"`
	Domain   string `json:"domain"`
	Outbound string `json:"outbound"`
	Hits     int64  `json:"hits"`
	LastSeen int64  `json:"lastSeen"`
}

type GlobalSearchResponse struct {
	Query   string                    `json:"query"`
	IPs     []GlobalSearchIPMatch     `json:"ips"`
	Domains []GlobalSearchDomainMatch `json:"domains"`
}

func OpenStore(dbPath string, loc *time.Location) (*Store, error) {
	if loc == nil {
		loc = time.Local
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db dir: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	// Single connection eliminates SQLITE_BUSY under concurrent pollers + HTTP readers.
	db.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA temp_store=MEMORY;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}

	s := &Store{
		db:        db,
		loc:       loc,
		onlineSet: make(map[string]bool),
		recentIPs: make(map[string]map[string]int64),
	}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS client_totals (
			email TEXT PRIMARY KEY,
			client_group TEXT NOT NULL DEFAULT '',
			comment TEXT NOT NULL DEFAULT '',
			last_raw_up INTEGER NOT NULL DEFAULT 0,
			last_raw_down INTEGER NOT NULL DEFAULT 0,
			total_up INTEGER NOT NULL DEFAULT 0,
			total_down INTEGER NOT NULL DEFAULT 0,
			quota_total INTEGER NOT NULL DEFAULT 0,
			expiry_time INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			last_online INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS daily_traffic (
			date TEXT NOT NULL,
			email TEXT NOT NULL,
			up INTEGER NOT NULL DEFAULT 0,
			down INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (date, email)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_daily_traffic_email ON daily_traffic(email, date);`,
		`CREATE TABLE IF NOT EXISTS speed_buckets (
			bucket_ts INTEGER NOT NULL,
			email TEXT NOT NULL,
			up_bytes INTEGER NOT NULL DEFAULT 0,
			down_bytes INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (bucket_ts, email)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_speed_buckets_email_ts ON speed_buckets(email, bucket_ts);`,
		`CREATE TABLE IF NOT EXISTS client_ip_history (
			email TEXT NOT NULL,
			ip TEXT NOT NULL,
			first_seen INTEGER NOT NULL,
			last_seen INTEGER NOT NULL,
			hits INTEGER NOT NULL DEFAULT 1,
			approx_up INTEGER NOT NULL DEFAULT 0,
			approx_down INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (email, ip)
		);`,
		`CREATE TABLE IF NOT EXISTS daily_domain_stats (
			date TEXT NOT NULL,
			email TEXT NOT NULL,
			domain TEXT NOT NULL,
			outbound TEXT NOT NULL DEFAULT '',
			hits INTEGER NOT NULL DEFAULT 0,
			first_seen INTEGER NOT NULL,
			last_seen INTEGER NOT NULL,
			PRIMARY KEY (date, email, domain, outbound)
		);`,
		`CREATE INDEX IF NOT EXISTS idx_domain_stats_email_date ON daily_domain_stats(email, date);`,
		`CREATE TABLE IF NOT EXISTS log_cursor (
			path TEXT PRIMARY KEY,
			inode INTEGER NOT NULL DEFAULT 0,
			offset INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0
		);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}

	// Backward-compatible schema upgrade for existing monitor.db files.
	for _, alter := range []string{
		`ALTER TABLE client_totals ADD COLUMN client_group TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE client_totals ADD COLUMN comment TEXT NOT NULL DEFAULT '';`,
	} {
		if _, err := s.db.Exec(alter); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("alter client_totals: %w", err)
		}
	}
	return nil
}

func (s *Store) SetServerStatus(st *ServerStatus) {
	s.mu.Lock()
	s.serverStatus = st
	s.mu.Unlock()
}

func (s *Store) getServerStatus() *ServerStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.serverStatus == nil {
		return nil
	}
	cp := *s.serverStatus
	return &cp
}

// UpsertClientMetadata syncs group/comment metadata from /panel/api/clients/list.
func (s *Store) UpsertClientMetadata(rows []ClientMetaRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`UPDATE client_totals SET client_group = ?, comment = ? WHERE email = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, r := range rows {
		if r.Email == "" {
			continue
		}
		if _, err := stmt.Exec(r.Group, r.Comment, r.Email); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LifetimeSeeder optionally fetches historical lifetime traffic on first sight of a client.
type LifetimeSeeder func(email string) (up, down int64, ok bool)

// ApplyTrafficSnapshot computes per-client deltas since the last poll and updates
// cumulative totals, daily traffic, speed buckets, and single-IP approximate traffic.
func (s *Store) ApplyTrafficSnapshot(now time.Time, snap *TrafficSnapshot, bucketSeconds int, seeder LifetimeSeeder) error {
	if snap == nil {
		return nil
	}
	if bucketSeconds < 5 {
		bucketSeconds = 5
	}

	nowLocal := now.In(s.loc)
	dateStr := nowLocal.Format("2006-01-02")
	unixSec := now.Unix()
	bucketTS := (unixSec / int64(bucketSeconds)) * int64(bucketSeconds)

	// Collect online emails from /clients/onlines, OnlineTree, and recent LastOnline signals.
	onlineMap := make(map[string]bool, len(snap.OnlineEmails))
	for _, email := range snap.OnlineEmails {
		if email != "" {
			onlineMap[email] = true
		}
	}
	for _, emails := range snap.OnlineTree {
		for _, email := range emails {
			if email != "" {
				onlineMap[email] = true
			}
		}
	}
	isRecentOnlineTS := func(ts int64) bool {
		if ts <= 0 {
			return false
		}
		if ts > 1_000_000_000_000 {
			ts /= 1000
		}
		return unixSec-ts <= 90
	}
	for email, ts := range snap.LastOnlineMap {
		if email != "" && isRecentOnlineTS(ts) {
			onlineMap[email] = true
		}
	}
	for _, c := range snap.Clients {
		if c.Email != "" && isRecentOnlineTS(c.LastOnline) {
			onlineMap[c.Email] = true
		}
	}

	type prevState struct {
		lastUp    int64
		lastDown  int64
		totalUp   int64
		totalDown int64
	}
	existing := make(map[string]prevState, len(snap.Clients))
	rows, err := s.db.Query(`SELECT email, last_raw_up, last_raw_down, total_up, total_down FROM client_totals`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var email string
		var st prevState
		if err := rows.Scan(&email, &st.lastUp, &st.lastDown, &st.totalUp, &st.totalDown); err != nil {
			_ = rows.Close()
			return err
		}
		existing[email] = st
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	seededTotals := make(map[string][2]int64)
	if seeder != nil {
		for _, c := range snap.Clients {
			if c.Email == "" {
				continue
			}
			if _, seen := existing[c.Email]; !seen {
				if lu, ld, ok := seeder(c.Email); ok && (lu > c.Up || ld > c.Down) {
					seededTotals[c.Email] = [2]int64{lu, ld}
				}
			}
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmtTotals, err := tx.Prepare(`INSERT INTO client_totals
		(email, last_raw_up, last_raw_down, total_up, total_down, quota_total, expiry_time, enabled, last_online, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(email) DO UPDATE SET
			last_raw_up=excluded.last_raw_up,
			last_raw_down=excluded.last_raw_down,
			total_up=excluded.total_up,
			total_down=excluded.total_down,
			quota_total=excluded.quota_total,
			expiry_time=excluded.expiry_time,
			enabled=excluded.enabled,
			last_online=excluded.last_online,
			updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmtTotals.Close()

	stmtDaily, err := tx.Prepare(`INSERT INTO daily_traffic (date, email, up, down, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(date, email) DO UPDATE SET
			up=up+excluded.up,
			down=down+excluded.down,
			updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmtDaily.Close()

	stmtSpeed, err := tx.Prepare(`INSERT INTO speed_buckets (bucket_ts, email, up_bytes, down_bytes)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(bucket_ts, email) DO UPDATE SET
			up_bytes=up_bytes+excluded.up_bytes,
			down_bytes=down_bytes+excluded.down_bytes`)
	if err != nil {
		return err
	}
	defer stmtSpeed.Close()

	stmtIPApprox, err := tx.Prepare(`UPDATE client_ip_history SET approx_up = approx_up + ?, approx_down = approx_down + ? WHERE email = ? AND ip = ?`)
	if err != nil {
		return err
	}
	defer stmtIPApprox.Close()

	for _, c := range snap.Clients {
		if c.Email == "" {
			continue
		}
		enabledInt := 0
		if c.Enable {
			enabledInt = 1
		}

		st, seen := existing[c.Email]
		if !seen {
			initUp, initDown := c.Up, c.Down
			if seeded, ok := seededTotals[c.Email]; ok {
				if seeded[0] > initUp {
					initUp = seeded[0]
				}
				if seeded[1] > initDown {
					initDown = seeded[1]
				}
			}
			if _, err := stmtTotals.Exec(c.Email, c.Up, c.Down, initUp, initDown, c.Total, c.ExpiryTime, enabledInt, c.LastOnline, unixSec); err != nil {
				return err
			}
			continue
		}

		deltaUp := calcCounterDelta(st.lastUp, c.Up)
		deltaDown := calcCounterDelta(st.lastDown, c.Down)
		newTotalUp := st.totalUp + deltaUp
		newTotalDown := st.totalDown + deltaDown

		if _, err := stmtTotals.Exec(c.Email, c.Up, c.Down, newTotalUp, newTotalDown, c.Total, c.ExpiryTime, enabledInt, c.LastOnline, unixSec); err != nil {
			return err
		}

		if deltaUp > 0 || deltaDown > 0 {
			onlineMap[c.Email] = true
			if _, err := stmtDaily.Exec(dateStr, c.Email, deltaUp, deltaDown, unixSec); err != nil {
				return err
			}
			if _, err := stmtSpeed.Exec(bucketTS, c.Email, deltaUp, deltaDown); err != nil {
				return err
			}
			if singleIP, ok := s.singleActiveIP(c.Email, unixSec, 180); ok {
				if _, err := stmtIPApprox.Exec(deltaUp, deltaDown, c.Email, singleIP); err != nil {
					return err
				}
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	s.mu.Lock()
	if s.lastTrafficAt == nil {
		s.lastTrafficAt = make(map[string]int64)
	}
	// Track clients whose counters advanced in this snapshot so brief polling gaps stay online for 90s.
	for _, c := range snap.Clients {
		if c.Email == "" {
			continue
		}
		if st, seen := existing[c.Email]; seen {
			if calcCounterDelta(st.lastUp, c.Up) > 0 || calcCounterDelta(st.lastDown, c.Down) > 0 {
				s.lastTrafficAt[c.Email] = unixSec
			}
		}
	}
	for email, ts := range s.lastTrafficAt {
		if unixSec-ts <= 90 {
			onlineMap[email] = true
		} else {
			delete(s.lastTrafficAt, email)
		}
	}
	s.onlineSet = onlineMap
	s.lastPollAt = now
	s.mu.Unlock()
	return nil
}

func calcCounterDelta(prev, curr int64) int64 {
	if curr >= prev {
		return curr - prev
	}
	return curr
}

func (s *Store) singleActiveIP(email string, nowSec, windowSec int64) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ips := s.recentIPs[email]
	if len(ips) == 0 {
		return "", false
	}
	var candidate string
	count := 0
	cutoff := nowSec - windowSec
	for ip, ts := range ips {
		if ts >= cutoff {
			candidate = ip
			count++
			if count > 1 {
				return "", false
			}
		}
	}
	if count == 1 {
		return candidate, true
	}
	return "", false
}

// UpsertClientIPs persists observed client IPs permanently and refreshes recentIPs in memory.
func (s *Store) UpsertClientIPs(now time.Time, observed map[string][]ClientIPEntry) error {
	nowSec := now.Unix()
	recent := make(map[string]map[string]int64, len(observed))

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`INSERT INTO client_ip_history (email, ip, first_seen, last_seen, hits, approx_up, approx_down)
		VALUES (?, ?, ?, ?, 1, 0, 0)
		ON CONFLICT(email, ip) DO UPDATE SET
			first_seen = MIN(first_seen, excluded.first_seen),
			last_seen  = MAX(last_seen, excluded.last_seen),
			hits       = CASE WHEN excluded.last_seen > client_ip_history.last_seen THEN client_ip_history.hits + 1 ELSE client_ip_history.hits END`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for email, entries := range observed {
		if email == "" || len(entries) == 0 {
			continue
		}
		m := make(map[string]int64, len(entries))
		for _, e := range entries {
			if e.IP == "" {
				continue
			}
			ts := e.Timestamp
			if ts <= 0 {
				ts = nowSec
			}
			if prev, ok := m[e.IP]; !ok || ts > prev {
				m[e.IP] = ts
			}
			if _, err := stmt.Exec(email, e.IP, ts, ts); err != nil {
				return err
			}
		}
		if len(m) > 0 {
			recent[email] = m
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	s.mu.Lock()
	s.recentIPs = recent
	s.mu.Unlock()
	return nil
}

// RecordDomainHits aggregates parsed access log hits in memory and upserts them in one transaction.
func (s *Store) RecordDomainHits(hits []DomainHit) error {
	if len(hits) == 0 {
		return nil
	}
	type aggKey struct {
		date     string
		email    string
		domain   string
		outbound string
	}
	type aggVal struct {
		hits      int64
		firstSeen int64
		lastSeen  int64
	}
	grouped := make(map[aggKey]*aggVal)
	for _, h := range hits {
		k := aggKey{date: h.Date, email: h.Email, domain: h.Domain, outbound: h.Outbound}
		v, ok := grouped[k]
		if !ok {
			grouped[k] = &aggVal{hits: 1, firstSeen: h.UnixSec, lastSeen: h.UnixSec}
			continue
		}
		v.hits++
		if h.UnixSec < v.firstSeen {
			v.firstSeen = h.UnixSec
		}
		if h.UnixSec > v.lastSeen {
			v.lastSeen = h.UnixSec
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`INSERT INTO daily_domain_stats (date, email, domain, outbound, hits, first_seen, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(date, email, domain, outbound) DO UPDATE SET
			hits = hits + excluded.hits,
			first_seen = MIN(first_seen, excluded.first_seen),
			last_seen = MAX(last_seen, excluded.last_seen)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for k, v := range grouped {
		if _, err := stmt.Exec(k.date, k.email, k.domain, k.outbound, v.hits, v.firstSeen, v.lastSeen); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) GetLogCursor(path string) (LogCursor, error) {
	var c LogCursor
	c.Path = path
	err := s.db.QueryRow(`SELECT inode, offset FROM log_cursor WHERE path = ?`, path).Scan(&c.Inode, &c.Offset)
	if err == sql.ErrNoRows {
		return c, nil
	}
	return c, err
}

func (s *Store) SaveLogCursor(c LogCursor) error {
	_, err := s.db.Exec(`INSERT INTO log_cursor (path, inode, offset, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET inode=excluded.inode, offset=excluded.offset, updated_at=excluded.updated_at`,
		c.Path, c.Inode, c.Offset, time.Now().Unix())
	return err
}

func (s *Store) PruneOldData(now time.Time, speedRetentionDays, domainRetentionDays int) error {
	if speedRetentionDays > 0 {
		cutoff := now.AddDate(0, 0, -speedRetentionDays).Unix()
		if _, err := s.db.Exec(`DELETE FROM speed_buckets WHERE bucket_ts < ?`, cutoff); err != nil {
			return err
		}
	}
	if domainRetentionDays > 0 {
		cutoffDate := now.In(s.loc).AddDate(0, 0, -domainRetentionDays).Format("2006-01-02")
		if _, err := s.db.Exec(`DELETE FROM daily_domain_stats WHERE date < ?`, cutoffDate); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetOverview(date string, trendDays int) (*OverviewResponse, error) {
	now := time.Now().In(s.loc)
	if date == "" {
		date = now.Format("2006-01-02")
	}
	if trendDays <= 0 || trendDays > 90 {
		trendDays = 30
	}

	s.mu.RLock()
	onlineMap := make(map[string]bool, len(s.onlineSet))
	for k, v := range s.onlineSet {
		onlineMap[k] = v
	}
	s.mu.RUnlock()

	out := &OverviewResponse{
		Date:            date,
		ServerNow:       now.Unix(),
		ServerStatus:    s.getServerStatus(),
		AvailableGroups: []string{},
		DailySeries:     []DailyTrafficRow{},
		Clients:         []ClientOverviewEntry{},
	}

	rows, err := s.db.Query(`
		SELECT
			t.email,
			t.client_group,
			t.comment,
			t.enabled,
			t.last_raw_up,
			t.last_raw_down,
			t.quota_total,
			t.expiry_time,
			COALESCE(d.up, 0),
			COALESCE(d.down, 0),
			t.total_up,
			t.total_down,
			t.last_online,
			COALESCE(ip_cnt.cnt, 0),
			COALESCE(dom_cnt.cnt, 0)
		FROM client_totals t
		LEFT JOIN daily_traffic d ON d.email = t.email AND d.date = ?
		LEFT JOIN (SELECT email, COUNT(*) AS cnt FROM client_ip_history GROUP BY email) ip_cnt ON ip_cnt.email = t.email
		LEFT JOIN (SELECT email, COUNT(DISTINCT domain) AS cnt FROM daily_domain_stats GROUP BY email) dom_cnt ON dom_cnt.email = t.email
		ORDER BY (COALESCE(d.up, 0) + COALESCE(d.down, 0)) DESC, (t.total_up + t.total_down) DESC, t.email ASC`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	groupSeen := make(map[string]bool)
	for rows.Next() {
		var item ClientOverviewEntry
		var enabledInt int
		if err := rows.Scan(
			&item.Email, &item.Group, &item.Comment, &enabledInt, &item.CurrentUp, &item.CurrentDown,
			&item.QuotaTotal, &item.ExpiryTime, &item.TodayUp, &item.TodayDown,
			&item.TotalUp, &item.TotalDown, &item.LastOnline, &item.IPCount, &item.DomainCount,
		); err != nil {
			return nil, err
		}
		item.Enabled = enabledInt != 0
		item.Online = onlineMap[item.Email]
		if item.Group != "" && !groupSeen[item.Group] {
			groupSeen[item.Group] = true
			out.AvailableGroups = append(out.AvailableGroups, item.Group)
		}
		if item.Online {
			out.OnlineClients++
		}
		if item.TodayUp+item.TodayDown > 0 {
			out.ActiveClients++
		}
		out.TodayUp += item.TodayUp
		out.TodayDown += item.TodayDown
		out.TotalUp += item.TotalUp
		out.TotalDown += item.TotalDown
		out.Clients = append(out.Clients, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Strings(out.AvailableGroups)

	_ = s.db.QueryRow(`SELECT COUNT(DISTINCT ip) FROM client_ip_history`).Scan(&out.UniqueIPs)
	_ = s.db.QueryRow(`SELECT COUNT(DISTINCT domain) FROM daily_domain_stats`).Scan(&out.UniqueDomains)

	dateRows, err := s.db.Query(`SELECT DISTINCT date FROM daily_traffic ORDER BY date DESC LIMIT 90`)
	if err == nil {
		defer dateRows.Close()
		seenToday := false
		for dateRows.Next() {
			var d string
			if dateRows.Scan(&d) == nil {
				if d == date {
					seenToday = true
				}
				out.AvailableDates = append(out.AvailableDates, d)
			}
		}
		if !seenToday {
			out.AvailableDates = append([]string{date}, out.AvailableDates...)
		}
	}

	seriesRows, err := s.db.Query(`SELECT date, SUM(up), SUM(down) FROM daily_traffic GROUP BY date ORDER BY date DESC LIMIT ?`, trendDays)
	if err == nil {
		defer seriesRows.Close()
		var desc []DailyTrafficRow
		for seriesRows.Next() {
			var r DailyTrafficRow
			if seriesRows.Scan(&r.Date, &r.Up, &r.Down) == nil {
				desc = append(desc, r)
			}
		}
		for i := len(desc) - 1; i >= 0; i-- {
			out.DailySeries = append(out.DailySeries, desc[i])
		}
	}

	return out, nil
}

func (s *Store) GetBatchSummary(date string) (map[string]ClientBatchSummary, error) {
	if date == "" {
		date = time.Now().In(s.loc).Format("2006-01-02")
	}
	s.mu.RLock()
	onlineMap := make(map[string]bool, len(s.onlineSet))
	for k, v := range s.onlineSet {
		onlineMap[k] = v
	}
	s.mu.RUnlock()

	rows, err := s.db.Query(`
		SELECT
			t.email,
			COALESCE(d.up, 0),
			COALESCE(d.down, 0),
			t.total_up,
			t.total_down,
			COALESCE(ip_cnt.cnt, 0),
			COALESCE(dom_cnt.cnt, 0)
		FROM client_totals t
		LEFT JOIN daily_traffic d ON d.email = t.email AND d.date = ?
		LEFT JOIN (SELECT email, COUNT(*) AS cnt FROM client_ip_history GROUP BY email) ip_cnt ON ip_cnt.email = t.email
		LEFT JOIN (SELECT email, COUNT(DISTINCT domain) AS cnt FROM daily_domain_stats GROUP BY email) dom_cnt ON dom_cnt.email = t.email`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string]ClientBatchSummary)
	for rows.Next() {
		var item ClientBatchSummary
		if err := rows.Scan(&item.Email, &item.TodayUp, &item.TodayDown, &item.TotalUp, &item.TotalDown, &item.IPCount, &item.DomainCount); err != nil {
			return nil, err
		}
		item.Online = onlineMap[item.Email]
		res[item.Email] = item
	}
	return res, rows.Err()
}

func (s *Store) GetClientDetail(email string) (*ClientDetailResponse, error) {
	detail := &ClientDetailResponse{
		Email: email,
		Daily: []DailyTrafficRow{},
		IPs:   []IPHistoryRow{},
	}
	var enabledInt int
	err := s.db.QueryRow(`SELECT client_group, comment, enabled, last_raw_up, last_raw_down, total_up, total_down, quota_total, expiry_time, last_online FROM client_totals WHERE email = ?`, email).
		Scan(&detail.Group, &detail.Comment, &enabledInt, &detail.CurrentUp, &detail.CurrentDown, &detail.TotalUp, &detail.TotalDown, &detail.QuotaTotal, &detail.ExpiryTime, &detail.LastOnline)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil {
		detail.Enabled = enabledInt != 0
	}

	s.mu.RLock()
	detail.Online = s.onlineSet[email]
	s.mu.RUnlock()

	dRows, err := s.db.Query(`SELECT date, up, down FROM daily_traffic WHERE email = ? ORDER BY date DESC LIMIT 365`, email)
	if err != nil {
		return nil, err
	}
	for dRows.Next() {
		var row DailyTrafficRow
		if err := dRows.Scan(&row.Date, &row.Up, &row.Down); err != nil {
			_ = dRows.Close()
			return nil, err
		}
		detail.Daily = append(detail.Daily, row)
	}
	_ = dRows.Close()

	iRows, err := s.db.Query(`SELECT ip, first_seen, last_seen, hits, approx_up, approx_down FROM client_ip_history WHERE email = ? ORDER BY last_seen DESC, hits DESC`, email)
	if err != nil {
		return nil, err
	}
	for iRows.Next() {
		var row IPHistoryRow
		if err := iRows.Scan(&row.IP, &row.FirstSeen, &row.LastSeen, &row.Hits, &row.ApproxUp, &row.ApproxDown); err != nil {
			_ = iRows.Close()
			return nil, err
		}
		detail.IPs = append(detail.IPs, row)
	}
	_ = iRows.Close()

	return detail, nil
}

func (s *Store) GetClientSpeed(email, date string, baseBucketSeconds, displayBucketSeconds int) (*SpeedSeriesResponse, error) {
	if date == "" {
		date = time.Now().In(s.loc).Format("2006-01-02")
	}
	if baseBucketSeconds < 5 {
		baseBucketSeconds = 60
	}
	if displayBucketSeconds < baseBucketSeconds {
		displayBucketSeconds = baseBucketSeconds
	}
	dayStart, err := time.ParseInLocation("2006-01-02", date, s.loc)
	if err != nil {
		return nil, fmt.Errorf("invalid date %q: %w", date, err)
	}
	startSec := dayStart.Unix()
	endSec := dayStart.Add(24 * time.Hour).Unix()

	rows, err := s.db.Query(`SELECT bucket_ts, up_bytes, down_bytes FROM speed_buckets WHERE email = ? AND bucket_ts >= ? AND bucket_ts < ? ORDER BY bucket_ts ASC`,
		email, startSec, endSec)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	grouped := make(map[int64][2]int64)
	var dayUp, dayDown int64
	step := int64(displayBucketSeconds)
	for rows.Next() {
		var ts, up, down int64
		if err := rows.Scan(&ts, &up, &down); err != nil {
			return nil, err
		}
		dayUp += up
		dayDown += down
		aligned := (ts / step) * step
		cur := grouped[aligned]
		cur[0] += up
		cur[1] += down
		grouped[aligned] = cur
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	keys := make([]int64, 0, len(grouped))
	for k := range grouped {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	points := make([]SpeedPoint, 0, len(keys))
	var peakUp, peakDown float64
	for _, ts := range keys {
		vals := grouped[ts]
		upBps := float64(vals[0]*8) / float64(displayBucketSeconds)
		downBps := float64(vals[1]*8) / float64(displayBucketSeconds)
		if upBps > peakUp {
			peakUp = upBps
		}
		if downBps > peakDown {
			peakDown = downBps
		}
		points = append(points, SpeedPoint{
			Timestamp: ts,
			UpBps:     upBps,
			DownBps:   downBps,
			UpBytes:   vals[0],
			DownBytes: vals[1],
		})
	}

	return &SpeedSeriesResponse{
		Email:         email,
		Date:          date,
		BucketSeconds: displayBucketSeconds,
		DayUp:         dayUp,
		DayDown:       dayDown,
		PeakUpBps:     peakUp,
		PeakDownBps:   peakDown,
		Points:        points,
	}, nil
}

func isPureIPTarget(domain string) bool {
	host := strings.TrimSpace(domain)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return net.ParseIP(host) != nil
}

func (s *Store) GetClientDomains(email, date, query, outbound string, hideIP bool, limit int) (*DomainListResponse, error) {
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	if date == "" {
		date = "all"
	}
	out := &DomainListResponse{
		Email:   email,
		Date:    date,
		Domains: []DomainStatRow{},
	}

	var args []any
	var where []string
	where = append(where, "email = ?")
	args = append(args, email)
	if date != "all" {
		where = append(where, "date = ?")
		args = append(args, date)
	}
	if ob := strings.TrimSpace(outbound); ob != "" {
		where = append(where, "LOWER(outbound) = ?")
		args = append(args, strings.ToLower(ob))
	}
	if q := strings.TrimSpace(strings.ToLower(query)); q != "" {
		where = append(where, "LOWER(domain) LIKE ?")
		args = append(args, "%"+q+"%")
	}
	whereSQL := strings.Join(where, " AND ")

	querySQL := `SELECT domain, outbound, SUM(hits) AS total_hits, MIN(first_seen), MAX(last_seen)
		FROM daily_domain_stats
		WHERE ` + whereSQL + `
		GROUP BY domain, outbound
		ORDER BY total_hits DESC, MAX(last_seen) DESC`
	rows, err := s.db.Query(querySQL, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var row DomainStatRow
		if err := rows.Scan(&row.Domain, &row.Outbound, &row.Hits, &row.FirstSeen, &row.LastSeen); err != nil {
			return nil, err
		}
		if hideIP && isPureIPTarget(row.Domain) {
			continue
		}
		out.Total++
		out.TotalHits += row.Hits
		if len(out.Domains) < limit {
			out.Domains = append(out.Domains, row)
		}
	}
	return out, rows.Err()
}

func (s *Store) SearchGlobal(query string, limit int) (*GlobalSearchResponse, error) {
	q := strings.TrimSpace(strings.ToLower(query))
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	res := &GlobalSearchResponse{
		Query:   strings.TrimSpace(query),
		IPs:     []GlobalSearchIPMatch{},
		Domains: []GlobalSearchDomainMatch{},
	}
	if q == "" {
		return res, nil
	}
	like := "%" + q + "%"

	ipRows, err := s.db.Query(`SELECT email, ip, first_seen, last_seen, hits
		FROM client_ip_history
		WHERE LOWER(ip) LIKE ? OR LOWER(email) LIKE ?
		ORDER BY last_seen DESC, hits DESC
		LIMIT ?`, like, like, limit)
	if err != nil {
		return nil, err
	}
	for ipRows.Next() {
		var m GlobalSearchIPMatch
		if err := ipRows.Scan(&m.Email, &m.IP, &m.FirstSeen, &m.LastSeen, &m.Hits); err != nil {
			_ = ipRows.Close()
			return nil, err
		}
		res.IPs = append(res.IPs, m)
	}
	_ = ipRows.Close()

	domRows, err := s.db.Query(`SELECT email, domain, outbound, SUM(hits) AS total_hits, MAX(last_seen)
		FROM daily_domain_stats
		WHERE LOWER(domain) LIKE ?
		GROUP BY email, domain, outbound
		ORDER BY total_hits DESC, MAX(last_seen) DESC
		LIMIT ?`, like, limit)
	if err != nil {
		return nil, err
	}
	for domRows.Next() {
		var m GlobalSearchDomainMatch
		if err := domRows.Scan(&m.Email, &m.Domain, &m.Outbound, &m.Hits, &m.LastSeen); err != nil {
			_ = domRows.Close()
			return nil, err
		}
		res.Domains = append(res.Domains, m)
	}
	_ = domRows.Close()
	return res, nil
}
