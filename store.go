package main

import (
	"database/sql"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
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

// cachedClientState mirrors client_totals in memory to skip redundant SQLite writes on idle polls.
type cachedClientState struct {
	lastUp     int64
	lastDown   int64
	totalUp    int64
	totalDown  int64
	quotaTotal int64
	expiryTime int64
	enabled    int
	lastOnline int64
	resetCount int
	updatedAt  int64
	group      string
	comment    string
	subID      string
}

type cachedCounts struct {
	ipByEmail     map[string]int
	domByEmail    map[string]int
	uniqueIPs     int
	uniqueDomains int
	dirty         bool
}

const DefaultActiveIPWindowSeconds int64 = 180

// Store persists traffic, speed buckets, IP history, and domain history in SQLite.
type Store struct {
	db  *sql.DB
	loc *time.Location

	mu                      sync.RWMutex
	onlineSet               map[string]bool
	lastTrafficAt           map[string]int64
	recentIPs               map[string]map[string]int64
	logIPs                  map[string]map[string]int64
	clientCache             map[string]cachedClientState
	ipLastSeen              map[string]int64
	counts                  cachedCounts
	serverStatus            *ServerStatus
	lastPollAt              time.Time
	multiplierMasterEnabled bool
	lastQuotaAt             int64
	lastQuotaErr            string
	lastQuotaSummary        string
	lastMultAt              int64
	lastMultErr             string
	lastMultSummary         string
}

type ActiveNodeIPEntry struct {
	IP       string   `json:"ip"`
	LastSeen int64    `json:"lastSeen"`
	Emails   []string `json:"emails"`
}

// OverviewResponse is returned by GET /api/overview.
type OverviewResponse struct {
	Date                     string                `json:"date"`
	ServerNow                int64                 `json:"serverNow"`
	TodayUp                  int64                 `json:"todayUp"`
	TodayDown                int64                 `json:"todayDown"`
	TodayBilledUp            int64                 `json:"todayBilledUp"`
	TodayBilledDown          int64                 `json:"todayBilledDown"`
	TotalUp                  int64                 `json:"totalUp"`
	TotalDown                int64                 `json:"totalDown"`
	TotalBilledUp            int64                 `json:"totalBilledUp"`
	TotalBilledDown          int64                 `json:"totalBilledDown"`
	CycleInjectedUp          int64                 `json:"cycleInjectedUp"`
	CycleInjectedDown        int64                 `json:"cycleInjectedDown"`
	TotalInjectedUp          int64                 `json:"totalInjectedUp"`
	TotalInjectedDown        int64                 `json:"totalInjectedDown"`
	ActiveClients            int                   `json:"activeClients"`
	OnlineClients            int                   `json:"onlineClients"`
	ActiveIPs                int                   `json:"activeIps"`
	ActiveWindowSeconds      int64                 `json:"activeWindowSeconds"`
	ActiveIPList             []ActiveNodeIPEntry   `json:"activeIpList,omitempty"`
	UniqueIPs                int                   `json:"uniqueIps"`
	UniqueDomains            int                   `json:"uniqueDomains"`
	DailyQuotaEnabled           bool                  `json:"dailyQuotaEnabled"`
	DailyQuotaIncludeMultiplier bool                  `json:"dailyQuotaIncludeMultiplier"`
	DailyQuotaShowOnSub         bool                  `json:"dailyQuotaShowOnSub"`
	DefaultDailyQuotaBytes      int64                 `json:"defaultDailyQuotaBytes"`
	DailyQuotaPausedCount    int                   `json:"dailyQuotaPausedCount"`
	TrafficMultiplierEnabled bool                  `json:"trafficMultiplierEnabled"`
	AvailableDates           []string              `json:"availableDates"`
	AvailableGroups          []string              `json:"availableGroups"`
	DailySeries              []DailyTrafficRow     `json:"dailySeries"`
	VPSCycle                 *VPSCycleStatus       `json:"vpsCycle,omitempty"`
	ServerStatus             *ServerStatus         `json:"serverStatus,omitempty"`
	Clients                  []ClientOverviewEntry `json:"clients"`
}

type ClientOverviewEntry struct {
	Email                   string  `json:"email"`
	SubID                   string  `json:"subId,omitempty"`
	Group                   string  `json:"group"`
	Comment                 string  `json:"comment"`
	Enabled                 bool    `json:"enabled"`
	Online                  bool    `json:"online"`
	CurrentUp               int64   `json:"currentUp"`
	CurrentDown             int64   `json:"currentDown"`
	CycleRealUp             int64   `json:"cycleRealUp"`
	CycleRealDown           int64   `json:"cycleRealDown"`
	CycleInjectedUp         int64   `json:"cycleInjectedUp"`
	CycleInjectedDown       int64   `json:"cycleInjectedDown"`
	PendingMultiplierUp     int64   `json:"pendingMultiplierUp"`
	PendingMultiplierDown   int64   `json:"pendingMultiplierDown"`
	TotalInjectedUp         int64   `json:"totalInjectedUp"`
	TotalInjectedDown       int64   `json:"totalInjectedDown"`
	RuleMultiplier          float64 `json:"ruleMultiplier"`
	MultiplierSource        string  `json:"multiplierSource,omitempty"`
	MultiplierMinCycleBytes int64   `json:"multiplierMinCycleBytes,omitempty"`
	MultiplierMinDailyBytes int64   `json:"multiplierMinDailyBytes,omitempty"`
	MultiplierActive        bool    `json:"multiplierActive,omitempty"`
	QuotaTotal              int64   `json:"quotaTotal"`
	ExpiryTime              int64   `json:"expiryTime"`
	TodayUp                 int64   `json:"todayUp"`
	TodayDown               int64   `json:"todayDown"`
	TodayBilledUp           int64   `json:"todayBilledUp,omitempty"`
	TodayBilledDown         int64   `json:"todayBilledDown,omitempty"`
	TotalUp                 int64   `json:"totalUp"`
	TotalDown               int64   `json:"totalDown"`
	DailyLimitBytes         int64   `json:"dailyLimitBytes"`
	DailyLimitSource        string  `json:"dailyLimitSource,omitempty"`
	PausedByDailyQuota      bool    `json:"pausedByDailyQuota,omitempty"`
	PausedDate              string  `json:"pausedDate,omitempty"`
	ActiveIPCount           int     `json:"activeIpCount"`
	IPCount                 int     `json:"ipCount"`
	DomainCount             int     `json:"domainCount"`
	LastOnline              int64   `json:"lastOnline"`
}

// ClientBatchSummary is returned by GET /api/clients/batch-summary for Violentmonkey.
type ClientBatchSummary struct {
	Email              string  `json:"email"`
	Online             bool    `json:"online"`
	TodayUp            int64   `json:"todayUp"`
	TodayDown          int64   `json:"todayDown"`
	TodayBilledUp      int64   `json:"todayBilledUp,omitempty"`
	TodayBilledDown    int64   `json:"todayBilledDown,omitempty"`
	TotalUp            int64   `json:"totalUp"`
	TotalDown          int64   `json:"totalDown"`
	CycleRealUp        int64   `json:"cycleRealUp"`
	CycleRealDown      int64   `json:"cycleRealDown"`
	CycleInjectedUp    int64   `json:"cycleInjectedUp"`
	CycleInjectedDown  int64   `json:"cycleInjectedDown"`
	RuleMultiplier     float64 `json:"ruleMultiplier"`
	MultiplierActive   bool    `json:"multiplierActive,omitempty"`
	DailyLimitBytes    int64   `json:"dailyLimitBytes"`
	DailyLimitSource   string  `json:"dailyLimitSource,omitempty"`
	PausedByDailyQuota bool    `json:"pausedByDailyQuota,omitempty"`
	PausedDate         string  `json:"pausedDate,omitempty"`
	ActiveIPCount      int     `json:"activeIpCount"`
	IPCount            int     `json:"ipCount"`
	DomainCount        int     `json:"domainCount"`
}

type DailyTrafficRow struct {
	Date        string  `json:"date"`
	Up          int64   `json:"up"`
	Down        int64   `json:"down"`
	BilledUp    int64   `json:"billedUp"`
	BilledDown  int64   `json:"billedDown"`
	PeakUpBps   float64 `json:"peakUpBps,omitempty"`
	PeakDownBps float64 `json:"peakDownBps,omitempty"`
}

type IPHistoryRow struct {
	IP         string `json:"ip"`
	FirstSeen  int64  `json:"firstSeen"`
	LastSeen   int64  `json:"lastSeen"`
	Hits       int64  `json:"hits"`
	ApproxUp   int64  `json:"approxUp"`
	ApproxDown int64  `json:"approxDown"`
	IsActive   bool   `json:"isActive,omitempty"`
}

type ClientDetailResponse struct {
	Email                   string            `json:"email"`
	SubID                   string            `json:"subId,omitempty"`
	Group                   string            `json:"group"`
	Comment                 string            `json:"comment"`
	Enabled                 bool              `json:"enabled"`
	Online                  bool              `json:"online"`
	CurrentUp               int64             `json:"currentUp"`
	CurrentDown             int64             `json:"currentDown"`
	CycleRealUp             int64             `json:"cycleRealUp"`
	CycleRealDown           int64             `json:"cycleRealDown"`
	CycleInjectedUp         int64             `json:"cycleInjectedUp"`
	CycleInjectedDown       int64             `json:"cycleInjectedDown"`
	PendingMultiplierUp     int64             `json:"pendingMultiplierUp"`
	PendingMultiplierDown   int64             `json:"pendingMultiplierDown"`
	TotalInjectedUp         int64             `json:"totalInjectedUp"`
	TotalInjectedDown       int64             `json:"totalInjectedDown"`
	RuleMultiplier          float64           `json:"ruleMultiplier"`
	MultiplierSource        string            `json:"multiplierSource,omitempty"`
	MultiplierMinCycleBytes int64             `json:"multiplierMinCycleBytes,omitempty"`
	MultiplierMinDailyBytes int64             `json:"multiplierMinDailyBytes,omitempty"`
	MultiplierActive        bool              `json:"multiplierActive,omitempty"`
	TotalUp                 int64             `json:"totalUp"`
	TotalDown               int64             `json:"totalDown"`
	QuotaTotal              int64             `json:"quotaTotal"`
	ExpiryTime              int64             `json:"expiryTime"`
	DailyLimitBytes         int64             `json:"dailyLimitBytes"`
	DailyLimitSource        string            `json:"dailyLimitSource,omitempty"`
	PausedByDailyQuota      bool              `json:"pausedByDailyQuota,omitempty"`
	PausedDate              string            `json:"pausedDate,omitempty"`
	LastOnline              int64             `json:"lastOnline"`
	ActiveIPCount           int               `json:"activeIpCount"`
	ActiveWindowSeconds     int64             `json:"activeWindowSeconds"`
	ActiveIPs               []IPHistoryRow    `json:"activeIps"`
	Daily                   []DailyTrafficRow `json:"daily"`
	IPs                     []IPHistoryRow    `json:"ips"`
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
	DayStart      int64        `json:"dayStart"`
	DayEnd        int64        `json:"dayEnd"`
	BucketSeconds int          `json:"bucketSeconds"`
	DayUp         int64        `json:"dayUp"`
	DayDown       int64        `json:"dayDown"`
	PeakUpBps     float64      `json:"peakUpBps"`
	PeakDownBps   float64      `json:"peakDownBps"`
	Points        []SpeedPoint `json:"points"`
}

type DomainStatRow struct {
	Domain    string   `json:"domain"`
	Outbound  string   `json:"outbound"`
	Proto     string   `json:"proto,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Hits      int64    `json:"hits"`
	FirstSeen int64    `json:"firstSeen"`
	LastSeen  int64    `json:"lastSeen"`
}

type DomainListResponse struct {
	Email     string           `json:"email"`
	Date      string           `json:"date"`
	Total     int              `json:"total"`
	TotalHits int64            `json:"totalHits"`
	TagCounts map[string]int64 `json:"tagCounts,omitempty"`
	Domains   []DomainStatRow  `json:"domains"`
}

type DomainDailyDetailRow struct {
	Date      string    `json:"date"`
	Hits      int64     `json:"hits"`
	FirstSeen int64     `json:"firstSeen"`
	LastSeen  int64     `json:"lastSeen"`
	Hours     [24]int64 `json:"hours"`
}

type DomainDetailStatsResponse struct {
	Email         string                 `json:"email"`
	Domain        string                 `json:"domain"`
	TotalHits     int64                  `json:"totalHits"`
	ActiveDays    int                    `json:"activeDays"`
	FirstSeen     int64                  `json:"firstSeen"`
	LastSeen      int64                  `json:"lastSeen"`
	HasHourlyData bool                   `json:"hasHourlyData"`
	HourlyTotals  [24]int64              `json:"hourlyTotals"`
	WeekdayHourly [7][24]int64           `json:"weekdayHourly"` // 0=Mon .. 6=Sun
	Daily         []DomainDailyDetailRow `json:"daily"`
}

type GlobalSearchIPMatch struct {
	Email     string `json:"email"`
	IP        string `json:"ip"`
	FirstSeen int64  `json:"firstSeen"`
	LastSeen  int64  `json:"lastSeen"`
	Hits      int64  `json:"hits"`
}

type GlobalSearchDomainMatch struct {
	Email    string   `json:"email"`
	Domain   string   `json:"domain"`
	Outbound string   `json:"outbound"`
	Proto    string   `json:"proto,omitempty"`
	Tags     []string `json:"tags,omitempty"`
	Hits     int64    `json:"hits"`
	LastSeen int64    `json:"lastSeen"`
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
		db:                      db,
		loc:                     loc,
		onlineSet:               make(map[string]bool),
		recentIPs:               make(map[string]map[string]int64),
		logIPs:                  make(map[string]map[string]int64),
		clientCache:             make(map[string]cachedClientState),
		ipLastSeen:              make(map[string]int64),
		multiplierMasterEnabled: true,
		counts: cachedCounts{
			ipByEmail:  make(map[string]int),
			domByEmail: make(map[string]int),
			dirty:      true,
		},
	}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := s.loadCaches(); err != nil {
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
			sub_id TEXT NOT NULL DEFAULT '',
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
			billed_up INTEGER NOT NULL DEFAULT 0,
			billed_down INTEGER NOT NULL DEFAULT 0,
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
		`CREATE TABLE IF NOT EXISTS monitor_settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS daily_quota_rules (
			scope_type TEXT NOT NULL,
			scope_key TEXT NOT NULL,
			limit_bytes INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (scope_type, scope_key)
		);`,
		`CREATE TABLE IF NOT EXISTS daily_quota_pauses (
			email TEXT PRIMARY KEY,
			paused_date TEXT NOT NULL,
			used_bytes INTEGER NOT NULL DEFAULT 0,
			limit_bytes INTEGER NOT NULL DEFAULT 0,
			paused_at INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS sub_notices (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			scope_type TEXT NOT NULL,
			scope_key TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			pinned INTEGER NOT NULL DEFAULT 0,
			sort_order INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS traffic_multiplier_rules (
			scope_type TEXT NOT NULL,
			scope_key TEXT NOT NULL,
			multiplier REAL NOT NULL DEFAULT 1.0,
			min_cycle_bytes INTEGER NOT NULL DEFAULT 0,
			min_daily_bytes INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (scope_type, scope_key)
		);`,
		`CREATE TABLE IF NOT EXISTS traffic_multiplier_state (
			email TEXT PRIMARY KEY,
			cycle_real_up INTEGER NOT NULL DEFAULT 0,
			cycle_real_down INTEGER NOT NULL DEFAULT 0,
			cycle_injected_up INTEGER NOT NULL DEFAULT 0,
			cycle_injected_down INTEGER NOT NULL DEFAULT 0,
			pending_up INTEGER NOT NULL DEFAULT 0,
			pending_down INTEGER NOT NULL DEFAULT 0,
			total_injected_up INTEGER NOT NULL DEFAULT 0,
			total_injected_down INTEGER NOT NULL DEFAULT 0,
			last_flush_at INTEGER NOT NULL DEFAULT 0,
			last_traffic_at INTEGER NOT NULL DEFAULT 0,
			last_reset_count INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL DEFAULT 0
		);`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}

	if err := s.migrateSubNoticesV2(); err != nil {
		return err
	}
	if err := s.migrateDailyTrafficBilled(); err != nil {
		return err
	}

	// Backward-compatible schema upgrade for existing monitor.db files.
	for _, alter := range []string{
		`ALTER TABLE client_totals ADD COLUMN client_group TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE client_totals ADD COLUMN comment TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE client_totals ADD COLUMN sub_id TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE client_totals ADD COLUMN reset_count INTEGER NOT NULL DEFAULT 0;`,
		`ALTER TABLE daily_domain_stats ADD COLUMN proto TEXT NOT NULL DEFAULT '';`,
		`ALTER TABLE daily_domain_stats ADD COLUMN hour_hits TEXT NOT NULL DEFAULT '';`,
	} {
		if _, err := s.db.Exec(alter); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return fmt.Errorf("alter table: %w", err)
		}
	}
	for _, idx := range []string{
		`CREATE INDEX IF NOT EXISTS idx_domain_stats_email_domain ON daily_domain_stats(email, domain);`,
		`CREATE INDEX IF NOT EXISTS idx_domain_stats_domain ON daily_domain_stats(domain);`,
		`CREATE INDEX IF NOT EXISTS idx_client_totals_sub_id ON client_totals(sub_id);`,
		`CREATE INDEX IF NOT EXISTS idx_sub_notices_scope ON sub_notices(scope_type, scope_key);`,
	} {
		if _, err := s.db.Exec(idx); err != nil {
			return fmt.Errorf("create index: %w", err)
		}
	}
	return s.normalizeStoredIPv6()
}

func (s *Store) migrateDailyTrafficBilled() error {
	rows, err := s.db.Query(`PRAGMA table_info(daily_traffic)`)
	if err != nil {
		return err
	}
	hasBilledUp := false
	hasBilledDown := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil {
			if name == "billed_up" {
				hasBilledUp = true
			} else if name == "billed_down" {
				hasBilledDown = true
			}
		}
	}
	_ = rows.Close()

	needBackfill := !hasBilledUp || !hasBilledDown
	if !hasBilledUp {
		if _, err := s.db.Exec(`ALTER TABLE daily_traffic ADD COLUMN billed_up INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return fmt.Errorf("alter daily_traffic add billed_up: %w", err)
		}
	}
	if !hasBilledDown {
		if _, err := s.db.Exec(`ALTER TABLE daily_traffic ADD COLUMN billed_down INTEGER NOT NULL DEFAULT 0;`); err != nil {
			return fmt.Errorf("alter daily_traffic add billed_down: %w", err)
		}
	}
	if needBackfill {
		if _, err := s.db.Exec(`UPDATE daily_traffic SET billed_up = up, billed_down = down WHERE billed_up = 0 AND billed_down = 0 AND (up > 0 OR down > 0);`); err != nil {
			return fmt.Errorf("backfill daily_traffic billed: %w", err)
		}
	}
	return nil
}

func (s *Store) normalizeStoredIPv6() error {
	rows, err := s.db.Query(`SELECT email, ip, first_seen, last_seen, hits, approx_up, approx_down FROM client_ip_history WHERE ip LIKE '[%]'`)
	if err != nil {
		return err
	}
	type bracketIPRow struct {
		email      string
		oldIP      string
		cleanIP    string
		firstSeen  int64
		lastSeen   int64
		hits       int64
		approxUp   int64
		approxDown int64
	}
	var pending []bracketIPRow
	for rows.Next() {
		var r bracketIPRow
		if err := rows.Scan(&r.email, &r.oldIP, &r.firstSeen, &r.lastSeen, &r.hits, &r.approxUp, &r.approxDown); err != nil {
			_ = rows.Close()
			return err
		}
		r.cleanIP = normalizeClientIP(r.oldIP)
		if r.cleanIP != "" && r.cleanIP != r.oldIP {
			pending = append(pending, r)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if len(pending) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmtUpsert, err := tx.Prepare(`INSERT INTO client_ip_history (email, ip, first_seen, last_seen, hits, approx_up, approx_down)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(email, ip) DO UPDATE SET
			first_seen = MIN(first_seen, excluded.first_seen),
			last_seen = MAX(last_seen, excluded.last_seen),
			hits = hits + excluded.hits,
			approx_up = approx_up + excluded.approx_up,
			approx_down = approx_down + excluded.approx_down`)
	if err != nil {
		return err
	}
	defer stmtUpsert.Close()

	stmtDel, err := tx.Prepare(`DELETE FROM client_ip_history WHERE email = ? AND ip = ?`)
	if err != nil {
		return err
	}
	defer stmtDel.Close()

	for _, r := range pending {
		if _, err := stmtUpsert.Exec(r.email, r.cleanIP, r.firstSeen, r.lastSeen, r.hits, r.approxUp, r.approxDown); err != nil {
			return err
		}
		if _, err := stmtDel.Exec(r.email, r.oldIP); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) loadCaches() error {
	cRows, err := s.db.Query(`SELECT email, client_group, comment, sub_id, last_raw_up, last_raw_down, total_up, total_down, quota_total, expiry_time, enabled, last_online, reset_count, updated_at FROM client_totals`)
	if err != nil {
		return err
	}
	clients := make(map[string]cachedClientState)
	for cRows.Next() {
		var email string
		var st cachedClientState
		if err := cRows.Scan(&email, &st.group, &st.comment, &st.subID, &st.lastUp, &st.lastDown, &st.totalUp, &st.totalDown, &st.quotaTotal, &st.expiryTime, &st.enabled, &st.lastOnline, &st.resetCount, &st.updatedAt); err != nil {
			_ = cRows.Close()
			return err
		}
		clients[email] = st
	}
	if err := cRows.Err(); err != nil {
		_ = cRows.Close()
		return err
	}
	_ = cRows.Close()

	iRows, err := s.db.Query(`SELECT email, ip, last_seen FROM client_ip_history`)
	if err != nil {
		return err
	}
	ips := make(map[string]int64)
	for iRows.Next() {
		var email, ip string
		var ts int64
		if err := iRows.Scan(&email, &ip, &ts); err != nil {
			_ = iRows.Close()
			return err
		}
		ips[email+"\x00"+ip] = ts
	}
	if err := iRows.Err(); err != nil {
		_ = iRows.Close()
		return err
	}
	_ = iRows.Close()

	s.mu.Lock()
	s.clientCache = clients
	s.ipLastSeen = ips
	s.mu.Unlock()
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

// UpsertClientMetadata syncs group/comment/subId metadata from /panel/api/clients/list.
func (s *Store) UpsertClientMetadata(rows []ClientMetaRow) error {
	if len(rows) == 0 {
		return nil
	}
	s.mu.RLock()
	var changed []ClientMetaRow
	for _, r := range rows {
		if r.Email == "" {
			continue
		}
		if st, ok := s.clientCache[r.Email]; ok {
			if st.group == r.Group && st.comment == r.Comment && st.subID == r.SubID {
				continue
			}
			changed = append(changed, r)
		}
	}
	s.mu.RUnlock()
	if len(changed) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`UPDATE client_totals SET client_group = ?, comment = ?, sub_id = ? WHERE email = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, r := range changed {
		if _, err := stmt.Exec(r.Group, r.Comment, r.SubID, r.Email); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.mu.Lock()
	for _, r := range changed {
		if st, ok := s.clientCache[r.Email]; ok {
			st.group = r.Group
			st.comment = r.Comment
			st.subID = r.SubID
			s.clientCache[r.Email] = st
		}
	}
	s.mu.Unlock()
	return nil
}

// LifetimeSeeder optionally fetches historical lifetime traffic on first sight of a client.
type LifetimeSeeder func(email string) (up, down int64, ok bool)

// coalesceSnapshotClients merges duplicate client rows (e.g. if the same email appears in multiple inbounds).
func coalesceSnapshotClients(rows []ClientTrafficRow) []ClientTrafficRow {
	if len(rows) <= 1 {
		return rows
	}
	idxByEmail := make(map[string]int, len(rows))
	out := make([]ClientTrafficRow, 0, len(rows))
	for _, r := range rows {
		if r.Email == "" {
			continue
		}
		if pos, ok := idxByEmail[r.Email]; ok {
			out[pos].Up += r.Up
			out[pos].Down += r.Down
			out[pos].Total += r.Total
			out[pos].Enable = out[pos].Enable || r.Enable
			out[pos].ResetCount += r.ResetCount
			if r.LastOnline > out[pos].LastOnline {
				out[pos].LastOnline = r.LastOnline
			}
			continue
		}
		idxByEmail[r.Email] = len(out)
		out = append(out, r)
	}
	return out
}

// ApplyTrafficSnapshot computes per-client deltas since the last poll and updates
// cumulative totals, daily traffic, speed buckets, and single-IP approximate traffic.
func (s *Store) ApplyTrafficSnapshot(now time.Time, snap *TrafficSnapshot, bucketSeconds int, seeder LifetimeSeeder) error {
	if snap == nil {
		return nil
	}
	if bucketSeconds < 5 {
		bucketSeconds = 5
	}
	clients := coalesceSnapshotClients(snap.Clients)

	nowLocal := now.In(s.loc)
	dateStr := nowLocal.Format("2006-01-02")
	dayStartTS := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, s.loc).Unix()
	unixSec := now.Unix()
	step := int64(bucketSeconds)
	bucketTS := (unixSec / step) * step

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
	for _, c := range clients {
		if c.Email != "" && isRecentOnlineTS(c.LastOnline) {
			onlineMap[c.Email] = true
		}
	}

	s.mu.RLock()
	existing := make(map[string]cachedClientState, len(s.clientCache))
	for k, v := range s.clientCache {
		existing[k] = v
	}
	prevPollSec := int64(0)
	if !s.lastPollAt.IsZero() {
		prevPollSec = s.lastPollAt.Unix()
	}
	multiplierMaster := s.multiplierMasterEnabled
	s.mu.RUnlock()

	mCtx, _ := s.loadMultiplierContext()
	mStates, err := s.loadMultiplierStatesMap()
	if err != nil {
		return err
	}
	todayTotals := make(map[string]int64)
	if multiplierMaster && mCtx != nil && mCtx.Enabled {
		dRows, err := s.db.Query(`SELECT email, up + down FROM daily_traffic WHERE date = ?`, dateStr)
		if err != nil {
			return err
		}
		for dRows.Next() {
			var em string
			var used int64
			if dRows.Scan(&em, &used) == nil {
				todayTotals[em] = used
			}
		}
		_ = dRows.Close()
	}

	seededTotals := make(map[string][2]int64)
	if seeder != nil {
		for _, c := range clients {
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
		(email, last_raw_up, last_raw_down, total_up, total_down, quota_total, expiry_time, enabled, last_online, reset_count, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(email) DO UPDATE SET
			last_raw_up=excluded.last_raw_up,
			last_raw_down=excluded.last_raw_down,
			total_up=excluded.total_up,
			total_down=excluded.total_down,
			quota_total=excluded.quota_total,
			expiry_time=excluded.expiry_time,
			enabled=excluded.enabled,
			last_online=excluded.last_online,
			reset_count=excluded.reset_count,
			updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmtTotals.Close()

	stmtDaily, err := tx.Prepare(`INSERT INTO daily_traffic (date, email, up, down, billed_up, billed_down, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(date, email) DO UPDATE SET
			up=up+excluded.up,
			down=down+excluded.down,
			billed_up=billed_up+excluded.billed_up,
			billed_down=billed_down+excluded.billed_down,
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

	stmtMultState, err := tx.Prepare(`INSERT INTO traffic_multiplier_state
		(email, cycle_real_up, cycle_real_down, cycle_injected_up, cycle_injected_down, pending_up, pending_down, total_injected_up, total_injected_down, last_flush_at, last_traffic_at, last_reset_count, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(email) DO UPDATE SET
			cycle_real_up=excluded.cycle_real_up,
			cycle_real_down=excluded.cycle_real_down,
			cycle_injected_up=excluded.cycle_injected_up,
			cycle_injected_down=excluded.cycle_injected_down,
			pending_up=excluded.pending_up,
			pending_down=excluded.pending_down,
			total_injected_up=excluded.total_injected_up,
			total_injected_down=excluded.total_injected_down,
			last_flush_at=excluded.last_flush_at,
			last_traffic_at=excluded.last_traffic_at,
			last_reset_count=excluded.last_reset_count,
			updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmtMultState.Close()

	nextCacheUpdates := make(map[string]cachedClientState)
	trafficDeltas := make(map[string]bool)

	for _, c := range clients {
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
			if _, err := stmtTotals.Exec(c.Email, c.Up, c.Down, initUp, initDown, c.Total, c.ExpiryTime, enabledInt, c.LastOnline, c.ResetCount, unixSec); err != nil {
				return err
			}
			if _, err := stmtMultState.Exec(c.Email, c.Up, c.Down, 0, 0, 0, 0, 0, 0, 0, 0, c.ResetCount, unixSec); err != nil {
				return err
			}
			nextCacheUpdates[c.Email] = cachedClientState{
				lastUp: c.Up, lastDown: c.Down, totalUp: initUp, totalDown: initDown,
				quotaTotal: c.Total, expiryTime: c.ExpiryTime, enabled: enabledInt,
				lastOnline: c.LastOnline, resetCount: c.ResetCount, updatedAt: unixSec,
			}
			continue
		}

		deltaUp := calcCounterDelta(st.lastUp, c.Up)
		deltaDown := calcCounterDelta(st.lastDown, c.Down)
		newTotalUp := st.totalUp + deltaUp
		newTotalDown := st.totalDown + deltaDown

		mSt, hasMSt := mStates[c.Email]
		if !hasMSt {
			mSt = MultiplierStateRow{
				Email:          c.Email,
				CycleRealUp:    st.lastUp,
				CycleRealDown:  st.lastDown,
				LastResetCount: st.resetCount,
			}
		}
		isReset := c.ResetCount != mSt.LastResetCount || c.Up < st.lastUp || c.Down < st.lastDown
		var prevCycleReal int64
		if isReset {
			prevCycleReal = 0
			mSt.CycleRealUp = c.Up
			mSt.CycleRealDown = c.Down
			mSt.CycleInjectedUp = 0
			mSt.CycleInjectedDown = 0
			mSt.PendingUp = 0
			mSt.PendingDown = 0
			mSt.LastResetCount = c.ResetCount
		} else {
			prevCycleReal = mSt.CycleRealUp + mSt.CycleRealDown
			mSt.CycleRealUp += deltaUp
			mSt.CycleRealDown += deltaDown
		}
		currCycleReal := mSt.CycleRealUp + mSt.CycleRealDown

		var extraUp, extraDown int64
		if deltaUp > 0 || deltaDown > 0 {
			mSt.LastTrafficAt = unixSec
			if multiplierMaster && mCtx != nil && mCtx.Enabled {
				rule, _ := mCtx.Resolve(c.Email, st.group)
				if rule.Multiplier > 1.0 {
					prevDaily := todayTotals[c.Email]
					currDaily := prevDaily + deltaUp + deltaDown
					frac := multiplierEligibleFraction(rule, prevCycleReal, currCycleReal, prevDaily, currDaily, deltaUp+deltaDown)
					if frac > 0 {
						factor := (rule.Multiplier - 1.0) * frac
						extraUp = int64(math.Round(float64(deltaUp) * factor))
						extraDown = int64(math.Round(float64(deltaDown) * factor))
						if extraUp > 0 {
							mSt.PendingUp += extraUp
						}
						if extraDown > 0 {
							mSt.PendingDown += extraDown
						}
					}
				}
			}
			todayTotals[c.Email] += deltaUp + deltaDown
		}

		if !hasMSt || isReset || deltaUp > 0 || deltaDown > 0 {
			mSt.UpdatedAt = unixSec
			if _, err := stmtMultState.Exec(
				mSt.Email, mSt.CycleRealUp, mSt.CycleRealDown, mSt.CycleInjectedUp, mSt.CycleInjectedDown,
				mSt.PendingUp, mSt.PendingDown, mSt.TotalInjectedUp, mSt.TotalInjectedDown,
				mSt.LastFlushAt, mSt.LastTrafficAt, mSt.LastResetCount, mSt.UpdatedAt,
			); err != nil {
				return err
			}
			mStates[c.Email] = mSt
		}

		changed := deltaUp > 0 || deltaDown > 0 ||
			st.lastUp != c.Up || st.lastDown != c.Down ||
			st.quotaTotal != c.Total || st.expiryTime != c.ExpiryTime ||
			st.enabled != enabledInt || st.lastOnline != c.LastOnline ||
			st.resetCount != c.ResetCount
		if changed {
			if _, err := stmtTotals.Exec(c.Email, c.Up, c.Down, newTotalUp, newTotalDown, c.Total, c.ExpiryTime, enabledInt, c.LastOnline, c.ResetCount, unixSec); err != nil {
				return err
			}
			st.lastUp = c.Up
			st.lastDown = c.Down
			st.totalUp = newTotalUp
			st.totalDown = newTotalDown
			st.quotaTotal = c.Total
			st.expiryTime = c.ExpiryTime
			st.enabled = enabledInt
			st.lastOnline = c.LastOnline
			st.resetCount = c.ResetCount
			st.updatedAt = unixSec
			nextCacheUpdates[c.Email] = st
		}

		if deltaUp > 0 || deltaDown > 0 {
			onlineMap[c.Email] = true
			trafficDeltas[c.Email] = true
			if _, err := stmtDaily.Exec(dateStr, c.Email, deltaUp, deltaDown, deltaUp+extraUp, deltaDown+extraDown, unixSec); err != nil {
				return err
			}

			clientPrevSec := prevPollSec
			if clientPrevSec <= 0 {
				clientPrevSec = st.updatedAt
			}
			// Spread traffic accumulated across a multi-bucket downtime gap to avoid fake spikes.
			if clientPrevSec > 0 && unixSec-clientPrevSec > step*2 {
				firstTS := ((clientPrevSec / step) + 1) * step
				if firstTS < dayStartTS {
					firstTS = dayStartTS
				}
				minStart := bucketTS - 359*step
				if firstTS < minStart {
					firstTS = minStart
				}
				n := ((bucketTS - firstTS) / step) + 1
				if n > 1 {
					upEach, upRem := deltaUp/n, deltaUp%n
					downEach, downRem := deltaDown/n, deltaDown%n
					for b := firstTS; b <= bucketTS; b += step {
						u, d := upEach, downEach
						if b == bucketTS {
							u += upRem
							d += downRem
						}
						if u > 0 || d > 0 {
							if _, err := stmtSpeed.Exec(b, c.Email, u, d); err != nil {
								return err
							}
						}
					}
				} else {
					if _, err := stmtSpeed.Exec(bucketTS, c.Email, deltaUp, deltaDown); err != nil {
						return err
					}
				}
			} else {
				if _, err := stmtSpeed.Exec(bucketTS, c.Email, deltaUp, deltaDown); err != nil {
					return err
				}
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
	for email, st := range nextCacheUpdates {
		if prev, ok := s.clientCache[email]; ok {
			st.group = prev.group
			st.comment = prev.comment
			st.subID = prev.subID
		}
		s.clientCache[email] = st
	}
	if s.lastTrafficAt == nil {
		s.lastTrafficAt = make(map[string]int64)
	}
	for email := range trafficDeltas {
		s.lastTrafficAt[email] = unixSec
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
	cutoff := nowSec - windowSec
	var candidate string
	seen := make(map[string]bool)
	checkMap := func(m map[string]int64) bool {
		for ip, ts := range m {
			if ts >= cutoff && !seen[ip] {
				seen[ip] = true
				candidate = ip
				if len(seen) > 1 {
					return false
				}
			}
		}
		return true
	}
	if !checkMap(s.recentIPs[email]) {
		return "", false
	}
	if !checkMap(s.logIPs[email]) {
		return "", false
	}
	if len(seen) == 1 {
		return candidate, true
	}
	return "", false
}

func (s *Store) snapshotActiveIPs(nowSec, windowSec int64) (map[string]map[string]int64, []ActiveNodeIPEntry) {
	if windowSec <= 0 {
		windowSec = DefaultActiveIPWindowSeconds
	}
	cutoff := nowSec - windowSec
	byEmail := make(map[string]map[string]int64)
	type ipAgg struct {
		lastSeen int64
		emails   map[string]bool
	}
	byIP := make(map[string]*ipAgg)

	add := func(email, ip string, ts int64) {
		if email == "" || ip == "" || ts < cutoff {
			return
		}
		m := byEmail[email]
		if m == nil {
			m = make(map[string]int64)
			byEmail[email] = m
		}
		if prev, ok := m[ip]; !ok || ts > prev {
			m[ip] = ts
		}
		agg := byIP[ip]
		if agg == nil {
			agg = &ipAgg{lastSeen: ts, emails: map[string]bool{email: true}}
			byIP[ip] = agg
		} else {
			if ts > agg.lastSeen {
				agg.lastSeen = ts
			}
			agg.emails[email] = true
		}
	}

	s.mu.RLock()
	for k, ts := range s.ipLastSeen {
		if ts < cutoff {
			continue
		}
		if idx := strings.IndexByte(k, 0); idx > 0 {
			add(k[:idx], k[idx+1:], ts)
		}
	}
	for email, ips := range s.recentIPs {
		for ip, ts := range ips {
			add(email, ip, ts)
		}
	}
	for email, ips := range s.logIPs {
		for ip, ts := range ips {
			add(email, ip, ts)
		}
	}
	s.mu.RUnlock()

	list := make([]ActiveNodeIPEntry, 0, len(byIP))
	for ip, agg := range byIP {
		emails := make([]string, 0, len(agg.emails))
		for em := range agg.emails {
			emails = append(emails, em)
		}
		sort.Strings(emails)
		list = append(list, ActiveNodeIPEntry{
			IP:       ip,
			LastSeen: agg.lastSeen,
			Emails:   emails,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].LastSeen != list[j].LastSeen {
			return list[i].LastSeen > list[j].LastSeen
		}
		return list[i].IP < list[j].IP
	})
	return byEmail, list
}

func (s *Store) GetActiveIPSnapshot() (int, []ActiveNodeIPEntry) {
	_, list := s.snapshotActiveIPs(time.Now().Unix(), DefaultActiveIPWindowSeconds)
	return len(list), list
}

// UpsertClientIPs persists observed client IPs permanently and refreshes recentIPs in memory.
func (s *Store) UpsertClientIPs(now time.Time, observed map[string][]ClientIPEntry) error {
	nowSec := now.Unix()
	recent := make(map[string]map[string]int64, len(observed))

	s.mu.RLock()
	knownLast := make(map[string]int64, len(s.ipLastSeen))
	for k, v := range s.ipLastSeen {
		knownLast[k] = v
	}
	s.mu.RUnlock()

	type pendingIP struct {
		email string
		ip    string
		ts    int64
		isNew bool
	}
	var updates []pendingIP

	for email, entries := range observed {
		if email == "" || len(entries) == 0 {
			continue
		}
		m := make(map[string]int64, len(entries))
		for _, e := range entries {
			cleanIP := normalizeClientIP(e.IP)
			if cleanIP == "" {
				continue
			}
			ts := e.Timestamp
			if ts > 1_000_000_000_000 {
				ts /= 1000
			}
			if ts <= 0 {
				ts = nowSec
			}
			if prev, ok := m[cleanIP]; !ok || ts > prev {
				m[cleanIP] = ts
			}
		}
		if len(m) > 0 {
			recent[email] = m
			for cleanIP, ts := range m {
				key := email + "\x00" + cleanIP
				prevTS, seen := knownLast[key]
				if !seen || ts > prevTS {
					updates = append(updates, pendingIP{email: email, ip: cleanIP, ts: ts, isNew: !seen})
				}
			}
		}
	}

	hasNewIP := false
	if len(updates) > 0 {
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

		for _, u := range updates {
			if _, err := stmt.Exec(u.email, u.ip, u.ts, u.ts); err != nil {
				return err
			}
			if u.isNew {
				hasNewIP = true
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}

	s.mu.Lock()
	s.recentIPs = recent
	for _, u := range updates {
		s.ipLastSeen[u.email+"\x00"+u.ip] = u.ts
	}
	if hasNewIP {
		s.counts.dirty = true
	}
	s.mu.Unlock()
	return nil
}

func parseHourHits(raw string) [24]int64 {
	var out [24]int64
	if strings.TrimSpace(raw) == "" {
		return out
	}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		hr, err1 := strconv.Atoi(strings.TrimSpace(k))
		cnt, err2 := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err1 == nil && err2 == nil && hr >= 0 && hr < 24 && cnt > 0 {
			out[hr] += cnt
		}
	}
	return out
}

func formatHourHits(h [24]int64) string {
	var b strings.Builder
	for hr := 0; hr < 24; hr++ {
		if h[hr] <= 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.Itoa(hr))
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(h[hr], 10))
	}
	return b.String()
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
		proto     string
		hits      int64
		firstSeen int64
		lastSeen  int64
		hours     [24]int64
	}
	grouped := make(map[aggKey]*aggVal)
	for _, h := range hits {
		k := aggKey{date: h.Date, email: h.Email, domain: h.Domain, outbound: h.Outbound}
		hr := time.Unix(h.UnixSec, 0).In(s.loc).Hour()
		v, ok := grouped[k]
		if !ok {
			av := &aggVal{proto: h.Proto, hits: 1, firstSeen: h.UnixSec, lastSeen: h.UnixSec}
			if hr >= 0 && hr < 24 {
				av.hours[hr] = 1
			}
			grouped[k] = av
			continue
		}
		v.hits++
		if hr >= 0 && hr < 24 {
			v.hours[hr]++
		}
		if h.Proto == "udp" || (v.proto == "" && h.Proto != "") {
			v.proto = h.Proto
		}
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

	stmtSelectHours, err := tx.Prepare(`SELECT hour_hits FROM daily_domain_stats WHERE date = ? AND email = ? AND domain = ? AND outbound = ?`)
	if err != nil {
		return err
	}
	defer stmtSelectHours.Close()

	stmt, err := tx.Prepare(`INSERT INTO daily_domain_stats (date, email, domain, outbound, proto, hits, first_seen, last_seen, hour_hits)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(date, email, domain, outbound) DO UPDATE SET
			proto = CASE WHEN daily_domain_stats.proto = 'udp' OR excluded.proto = 'udp' THEN 'udp' ELSE COALESCE(NULLIF(daily_domain_stats.proto, ''), excluded.proto) END,
			hits = hits + excluded.hits,
			first_seen = MIN(first_seen, excluded.first_seen),
			last_seen = MAX(last_seen, excluded.last_seen),
			hour_hits = excluded.hour_hits`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for k, v := range grouped {
		merged := v.hours
		var existingRaw string
		if err := stmtSelectHours.QueryRow(k.date, k.email, k.domain, k.outbound).Scan(&existingRaw); err == nil && existingRaw != "" {
			prev := parseHourHits(existingRaw)
			for hr := 0; hr < 24; hr++ {
				merged[hr] += prev[hr]
			}
		}
		if _, err := stmt.Exec(k.date, k.email, k.domain, k.outbound, v.proto, v.hits, v.firstSeen, v.lastSeen, formatHourHits(merged)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.mu.Lock()
	s.counts.dirty = true
	if s.logIPs == nil {
		s.logIPs = make(map[string]map[string]int64)
	}
	for _, h := range hits {
		if h.Email == "" || h.ClientIP == "" || h.UnixSec <= 0 {
			continue
		}
		m := s.logIPs[h.Email]
		if m == nil {
			m = make(map[string]int64)
			s.logIPs[h.Email] = m
		}
		if prev, ok := m[h.ClientIP]; !ok || h.UnixSec > prev {
			m[h.ClientIP] = h.UnixSec
		}
	}
	s.mu.Unlock()
	return nil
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
	pruned := false
	if speedRetentionDays > 0 {
		cutoff := now.AddDate(0, 0, -speedRetentionDays).Unix()
		if _, err := s.db.Exec(`DELETE FROM speed_buckets WHERE bucket_ts < ?`, cutoff); err != nil {
			return err
		}
		pruned = true
	}
	if domainRetentionDays > 0 {
		cutoffDate := now.In(s.loc).AddDate(0, 0, -domainRetentionDays).Format("2006-01-02")
		if _, err := s.db.Exec(`DELETE FROM daily_domain_stats WHERE date < ?`, cutoffDate); err != nil {
			return err
		}
		s.mu.Lock()
		s.counts.dirty = true
		s.mu.Unlock()
		pruned = true
	}
	if pruned {
		_, _ = s.db.Exec(`PRAGMA wal_checkpoint(PASSIVE);`)
	}
	return nil
}

func (s *Store) getOverviewCounts() (ipByEmail map[string]int, domByEmail map[string]int, uniqueIPs int, uniqueDomains int, err error) {
	s.mu.RLock()
	if !s.counts.dirty {
		ipCopy := make(map[string]int, len(s.counts.ipByEmail))
		for k, v := range s.counts.ipByEmail {
			ipCopy[k] = v
		}
		domCopy := make(map[string]int, len(s.counts.domByEmail))
		for k, v := range s.counts.domByEmail {
			domCopy[k] = v
		}
		uIP, uDom := s.counts.uniqueIPs, s.counts.uniqueDomains
		s.mu.RUnlock()
		return ipCopy, domCopy, uIP, uDom, nil
	}
	s.mu.RUnlock()

	ipMap := make(map[string]int)
	ipRows, err := s.db.Query(`SELECT email, COUNT(*) FROM client_ip_history GROUP BY email`)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	for ipRows.Next() {
		var email string
		var cnt int
		if scanErr := ipRows.Scan(&email, &cnt); scanErr == nil {
			ipMap[email] = cnt
		}
	}
	_ = ipRows.Close()

	domMap := make(map[string]int)
	domRows, err := s.db.Query(`SELECT email, COUNT(DISTINCT domain) FROM daily_domain_stats GROUP BY email`)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	for domRows.Next() {
		var email string
		var cnt int
		if scanErr := domRows.Scan(&email, &cnt); scanErr == nil {
			domMap[email] = cnt
		}
	}
	_ = domRows.Close()

	var uIP, uDom int
	_ = s.db.QueryRow(`SELECT COUNT(DISTINCT ip) FROM client_ip_history`).Scan(&uIP)
	_ = s.db.QueryRow(`SELECT COUNT(DISTINCT domain) FROM daily_domain_stats`).Scan(&uDom)

	s.mu.Lock()
	s.counts = cachedCounts{
		ipByEmail:     ipMap,
		domByEmail:    domMap,
		uniqueIPs:     uIP,
		uniqueDomains: uDom,
		dirty:         false,
	}
	ipCopy := make(map[string]int, len(ipMap))
	for k, v := range ipMap {
		ipCopy[k] = v
	}
	domCopy := make(map[string]int, len(domMap))
	for k, v := range domMap {
		domCopy[k] = v
	}
	s.mu.Unlock()
	return ipCopy, domCopy, uIP, uDom, nil
}

func (s *Store) GetOverview(date string, trendDays int) (*OverviewResponse, error) {
	now := time.Now().In(s.loc)
	if date == "" {
		date = now.Format("2006-01-02")
	}
	// trendDays == 0 means full history; negative defaults to 30.
	if trendDays < 0 {
		trendDays = 30
	}

	s.mu.RLock()
	onlineMap := make(map[string]bool, len(s.onlineSet))
	for k, v := range s.onlineSet {
		onlineMap[k] = v
	}
	s.mu.RUnlock()

	ipByEmail, domByEmail, uniqueIPs, uniqueDomains, err := s.getOverviewCounts()
	if err != nil {
		return nil, err
	}
	activeByEmail, activeList := s.snapshotActiveIPs(now.Unix(), DefaultActiveIPWindowSeconds)

	quotaCtx, _ := s.loadQuotaContext()
	mCtx, _ := s.loadMultiplierContext()
	mMaster := s.isTrafficMultiplierMasterEnabled()
	mEnabled := mMaster && mCtx != nil && mCtx.Enabled
	todayDate := now.Format("2006-01-02")

	todayUsedMap := make(map[string]int64)
	if date != todayDate && mEnabled {
		tRows, err := s.db.Query(`SELECT email, up + down FROM daily_traffic WHERE date = ?`, todayDate)
		if err == nil {
			for tRows.Next() {
				var em string
				var used int64
				if tRows.Scan(&em, &used) == nil {
					todayUsedMap[em] = used
				}
			}
			_ = tRows.Close()
		}
	}

	out := &OverviewResponse{
		Date:                     date,
		ServerNow:                now.Unix(),
		ActiveIPs:                len(activeList),
		ActiveWindowSeconds:      DefaultActiveIPWindowSeconds,
		ActiveIPList:             activeList,
		UniqueIPs:                uniqueIPs,
		UniqueDomains:            uniqueDomains,
		DailyQuotaEnabled:           quotaCtx.Enabled,
		DailyQuotaIncludeMultiplier: quotaCtx.IncludeMultiplier,
		DailyQuotaShowOnSub:         quotaCtx.ShowDailyOnSub,
		DefaultDailyQuotaBytes:      quotaCtx.DefaultLimitBytes,
		TrafficMultiplierEnabled: mEnabled,
		ServerStatus:             s.getServerStatus(),
		AvailableGroups:          []string{},
		DailySeries:              []DailyTrafficRow{},
		Clients:                  []ClientOverviewEntry{},
	}

	rows, err := s.db.Query(`
		SELECT
			t.email,
			t.sub_id,
			t.client_group,
			t.comment,
			t.enabled,
			t.last_raw_up,
			t.last_raw_down,
			COALESCE(m.cycle_real_up, t.last_raw_up),
			COALESCE(m.cycle_real_down, t.last_raw_down),
			COALESCE(m.cycle_injected_up, 0),
			COALESCE(m.cycle_injected_down, 0),
			COALESCE(m.pending_up, 0),
			COALESCE(m.pending_down, 0),
			COALESCE(m.total_injected_up, 0),
			COALESCE(m.total_injected_down, 0),
			t.quota_total,
			t.expiry_time,
			COALESCE(d.up, 0),
			COALESCE(d.down, 0),
			MAX(COALESCE(d.billed_up, 0), COALESCE(d.up, 0)),
			MAX(COALESCE(d.billed_down, 0), COALESCE(d.down, 0)),
			t.total_up,
			t.total_down,
			t.last_online
		FROM client_totals t
		LEFT JOIN daily_traffic d ON d.email = t.email AND d.date = ?
		LEFT JOIN traffic_multiplier_state m ON m.email = t.email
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
			&item.Email, &item.SubID, &item.Group, &item.Comment, &enabledInt, &item.CurrentUp, &item.CurrentDown,
			&item.CycleRealUp, &item.CycleRealDown, &item.CycleInjectedUp, &item.CycleInjectedDown,
			&item.PendingMultiplierUp, &item.PendingMultiplierDown, &item.TotalInjectedUp, &item.TotalInjectedDown,
			&item.QuotaTotal, &item.ExpiryTime, &item.TodayUp, &item.TodayDown,
			&item.TodayBilledUp, &item.TodayBilledDown,
			&item.TotalUp, &item.TotalDown, &item.LastOnline,
		); err != nil {
			return nil, err
		}
		item.Enabled = enabledInt != 0
		item.Online = onlineMap[item.Email]
		item.ActiveIPCount = len(activeByEmail[item.Email])
		item.IPCount = ipByEmail[item.Email]
		item.DomainCount = domByEmail[item.Email]
		item.DailyLimitBytes, item.DailyLimitSource = quotaCtx.Resolve(item.Email, item.Group)
		if p, ok := quotaCtx.Pauses[item.Email]; ok && p.PausedDate == todayDate {
			item.PausedByDailyQuota = true
			item.PausedDate = p.PausedDate
			out.DailyQuotaPausedCount++
		}
		rule, rSrc := mCtx.Resolve(item.Email, item.Group)
		item.RuleMultiplier = rule.Multiplier
		item.MultiplierSource = rSrc
		item.MultiplierMinCycleBytes = rule.MinCycleBytes
		item.MultiplierMinDailyBytes = rule.MinDailyBytes
		todayReal := item.TodayUp + item.TodayDown
		if date != todayDate {
			todayReal = todayUsedMap[item.Email]
		}
		if mEnabled && rule.IsActiveAt(item.CycleRealUp+item.CycleRealDown, todayReal) {
			item.MultiplierActive = true
		}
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
		out.TodayBilledUp += item.TodayBilledUp
		out.TodayBilledDown += item.TodayBilledDown
		out.TotalUp += item.TotalUp
		out.TotalDown += item.TotalDown
		out.CycleInjectedUp += item.CycleInjectedUp
		out.CycleInjectedDown += item.CycleInjectedDown
		out.TotalInjectedUp += item.TotalInjectedUp
		out.TotalInjectedDown += item.TotalInjectedDown
		out.Clients = append(out.Clients, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out.TotalBilledUp = out.TotalUp + out.TotalInjectedUp
	out.TotalBilledDown = out.TotalDown + out.TotalInjectedDown
	if vpsCycle, vErr := s.GetVPSCycleStatus(now); vErr == nil {
		out.VPSCycle = vpsCycle
	}
	sort.Strings(out.AvailableGroups)

	dateRows, err := s.db.Query(`SELECT DISTINCT date FROM daily_traffic ORDER BY date DESC`)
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

	var seriesRows *sql.Rows
	if trendDays == 0 {
		seriesRows, err = s.db.Query(`SELECT date, SUM(up), SUM(down), SUM(MAX(billed_up, up)), SUM(MAX(billed_down, down)) FROM daily_traffic GROUP BY date ORDER BY date DESC`)
	} else {
		seriesRows, err = s.db.Query(`SELECT date, SUM(up), SUM(down), SUM(MAX(billed_up, up)), SUM(MAX(billed_down, down)) FROM daily_traffic GROUP BY date ORDER BY date DESC LIMIT ?`, trendDays)
	}
	if err == nil {
		defer seriesRows.Close()
		var desc []DailyTrafficRow
		for seriesRows.Next() {
			var r DailyTrafficRow
			if seriesRows.Scan(&r.Date, &r.Up, &r.Down, &r.BilledUp, &r.BilledDown) == nil {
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
	todayStr := time.Now().In(s.loc).Format("2006-01-02")
	if date == "" {
		date = todayStr
	}
	s.mu.RLock()
	onlineMap := make(map[string]bool, len(s.onlineSet))
	for k, v := range s.onlineSet {
		onlineMap[k] = v
	}
	s.mu.RUnlock()

	ipByEmail, domByEmail, _, _, err := s.getOverviewCounts()
	if err != nil {
		return nil, err
	}
	activeByEmail, _ := s.snapshotActiveIPs(time.Now().Unix(), DefaultActiveIPWindowSeconds)
	quotaCtx, _ := s.loadQuotaContext()
	mCtx, _ := s.loadMultiplierContext()
	mEnabled := s.isTrafficMultiplierMasterEnabled() && mCtx != nil && mCtx.Enabled

	todayUsedMap := make(map[string]int64)
	if date != todayStr && mEnabled {
		tRows, err := s.db.Query(`SELECT email, up + down FROM daily_traffic WHERE date = ?`, todayStr)
		if err == nil {
			for tRows.Next() {
				var em string
				var used int64
				if tRows.Scan(&em, &used) == nil {
					todayUsedMap[em] = used
				}
			}
			_ = tRows.Close()
		}
	}

	rows, err := s.db.Query(`
		SELECT
			t.email,
			t.client_group,
			COALESCE(d.up, 0),
			COALESCE(d.down, 0),
			MAX(COALESCE(d.billed_up, 0), COALESCE(d.up, 0)),
			MAX(COALESCE(d.billed_down, 0), COALESCE(d.down, 0)),
			t.total_up,
			t.total_down,
			COALESCE(m.cycle_real_up, t.last_raw_up),
			COALESCE(m.cycle_real_down, t.last_raw_down),
			COALESCE(m.cycle_injected_up, 0),
			COALESCE(m.cycle_injected_down, 0)
		FROM client_totals t
		LEFT JOIN daily_traffic d ON d.email = t.email AND d.date = ?
		LEFT JOIN traffic_multiplier_state m ON m.email = t.email`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[string]ClientBatchSummary)
	for rows.Next() {
		var item ClientBatchSummary
		var grp string
		if err := rows.Scan(
			&item.Email, &grp, &item.TodayUp, &item.TodayDown,
			&item.TodayBilledUp, &item.TodayBilledDown,
			&item.TotalUp, &item.TotalDown,
			&item.CycleRealUp, &item.CycleRealDown, &item.CycleInjectedUp, &item.CycleInjectedDown,
		); err != nil {
			return nil, err
		}
		item.Online = onlineMap[item.Email]
		item.ActiveIPCount = len(activeByEmail[item.Email])
		item.IPCount = ipByEmail[item.Email]
		item.DomainCount = domByEmail[item.Email]
		item.DailyLimitBytes, item.DailyLimitSource = quotaCtx.Resolve(item.Email, grp)
		if p, ok := quotaCtx.Pauses[item.Email]; ok && p.PausedDate == todayStr {
			item.PausedByDailyQuota = true
			item.PausedDate = p.PausedDate
		}
		rule, _ := mCtx.Resolve(item.Email, grp)
		item.RuleMultiplier = rule.Multiplier
		todayReal := item.TodayUp + item.TodayDown
		if date != todayStr {
			todayReal = todayUsedMap[item.Email]
		}
		if mEnabled && rule.IsActiveAt(item.CycleRealUp+item.CycleRealDown, todayReal) {
			item.MultiplierActive = true
		}
		res[item.Email] = item
	}
	return res, rows.Err()
}

func (s *Store) GetClientDetail(email string, bucketSeconds ...int) (*ClientDetailResponse, error) {
	bSec := 60
	if len(bucketSeconds) > 0 && bucketSeconds[0] >= 5 {
		bSec = bucketSeconds[0]
	}
	detail := &ClientDetailResponse{
		Email:               email,
		ActiveWindowSeconds: DefaultActiveIPWindowSeconds,
		ActiveIPs:           []IPHistoryRow{},
		Daily:               []DailyTrafficRow{},
		IPs:                 []IPHistoryRow{},
	}
	var enabledInt int
	err := s.db.QueryRow(`SELECT
		t.sub_id, t.client_group, t.comment, t.enabled,
		t.last_raw_up, t.last_raw_down,
		COALESCE(m.cycle_real_up, t.last_raw_up),
		COALESCE(m.cycle_real_down, t.last_raw_down),
		COALESCE(m.cycle_injected_up, 0),
		COALESCE(m.cycle_injected_down, 0),
		COALESCE(m.pending_up, 0),
		COALESCE(m.pending_down, 0),
		COALESCE(m.total_injected_up, 0),
		COALESCE(m.total_injected_down, 0),
		t.total_up, t.total_down, t.quota_total, t.expiry_time, t.last_online
	FROM client_totals t
	LEFT JOIN traffic_multiplier_state m ON m.email = t.email
	WHERE t.email = ?`, email).
		Scan(
			&detail.SubID, &detail.Group, &detail.Comment, &enabledInt,
			&detail.CurrentUp, &detail.CurrentDown,
			&detail.CycleRealUp, &detail.CycleRealDown,
			&detail.CycleInjectedUp, &detail.CycleInjectedDown,
			&detail.PendingMultiplierUp, &detail.PendingMultiplierDown,
			&detail.TotalInjectedUp, &detail.TotalInjectedDown,
			&detail.TotalUp, &detail.TotalDown, &detail.QuotaTotal, &detail.ExpiryTime, &detail.LastOnline,
		)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil {
		detail.Enabled = enabledInt != 0
	}
	quotaCtx, _ := s.loadQuotaContext()
	detail.DailyLimitBytes, detail.DailyLimitSource = quotaCtx.Resolve(email, detail.Group)
	todayStr := time.Now().In(s.loc).Format("2006-01-02")
	if p, ok := quotaCtx.Pauses[email]; ok && p.PausedDate == todayStr {
		detail.PausedByDailyQuota = true
		detail.PausedDate = p.PausedDate
	}
	mCtx, _ := s.loadMultiplierContext()
	rule, rSrc := mCtx.Resolve(email, detail.Group)
	detail.RuleMultiplier = rule.Multiplier
	detail.MultiplierSource = rSrc
	detail.MultiplierMinCycleBytes = rule.MinCycleBytes
	detail.MultiplierMinDailyBytes = rule.MinDailyBytes
	var todayReal int64
	_ = s.db.QueryRow(`SELECT COALESCE(up + down, 0) FROM daily_traffic WHERE date = ? AND email = ?`, todayStr, email).Scan(&todayReal)
	if s.isTrafficMultiplierMasterEnabled() && mCtx != nil && mCtx.Enabled && rule.IsActiveAt(detail.CycleRealUp+detail.CycleRealDown, todayReal) {
		detail.MultiplierActive = true
	}

	s.mu.RLock()
	detail.Online = s.onlineSet[email]
	s.mu.RUnlock()

	dRows, err := s.db.Query(`SELECT date, up, down, MAX(billed_up, up), MAX(billed_down, down) FROM daily_traffic WHERE email = ? ORDER BY date DESC`, email)
	if err != nil {
		return nil, err
	}
	for dRows.Next() {
		var row DailyTrafficRow
		if err := dRows.Scan(&row.Date, &row.Up, &row.Down, &row.BilledUp, &row.BilledDown); err != nil {
			_ = dRows.Close()
			return nil, err
		}
		detail.Daily = append(detail.Daily, row)
	}
	_ = dRows.Close()

	// Compute per-day peak speeds for the last 35 days from speed_buckets.
	if len(detail.Daily) > 0 {
		cutoffTS := time.Now().In(s.loc).AddDate(0, 0, -35).Unix()
		pRows, err := s.db.Query(`SELECT bucket_ts, up_bytes, down_bytes FROM speed_buckets WHERE email = ? AND bucket_ts >= ?`, email, cutoffTS)
		if err == nil {
			type peakPair struct{ up, down float64 }
			peaks := make(map[string]peakPair)
			for pRows.Next() {
				var ts, upB, downB int64
				if pRows.Scan(&ts, &upB, &downB) == nil {
					dt := time.Unix(ts, 0).In(s.loc).Format("2006-01-02")
					upBps := float64(upB*8) / float64(bSec)
					downBps := float64(downB*8) / float64(bSec)
					cur := peaks[dt]
					if upBps > cur.up {
						cur.up = upBps
					}
					if downBps > cur.down {
						cur.down = downBps
					}
					peaks[dt] = cur
				}
			}
			_ = pRows.Close()
			for i := range detail.Daily {
				if p, ok := peaks[detail.Daily[i].Date]; ok {
					detail.Daily[i].PeakUpBps = p.up
					detail.Daily[i].PeakDownBps = p.down
				}
			}
		}
	}

	iRows, err := s.db.Query(`SELECT ip, first_seen, last_seen, hits, approx_up, approx_down FROM client_ip_history WHERE email = ? ORDER BY last_seen DESC, hits DESC`, email)
	if err != nil {
		return nil, err
	}
	activeByEmail, _ := s.snapshotActiveIPs(time.Now().Unix(), DefaultActiveIPWindowSeconds)
	activeForClient := activeByEmail[email]
	seenInDB := make(map[string]bool)
	for iRows.Next() {
		var row IPHistoryRow
		if err := iRows.Scan(&row.IP, &row.FirstSeen, &row.LastSeen, &row.Hits, &row.ApproxUp, &row.ApproxDown); err != nil {
			_ = iRows.Close()
			return nil, err
		}
		seenInDB[row.IP] = true
		if activeTS, ok := activeForClient[row.IP]; ok {
			if activeTS > row.LastSeen {
				row.LastSeen = activeTS
			}
			row.IsActive = true
			detail.ActiveIPs = append(detail.ActiveIPs, row)
		}
		detail.IPs = append(detail.IPs, row)
	}
	_ = iRows.Close()

	// Include newly seen active IPs from access.log before the next 60s IP poll persists them.
	for ip, ts := range activeForClient {
		if seenInDB[ip] {
			continue
		}
		row := IPHistoryRow{
			IP:        ip,
			FirstSeen: ts,
			LastSeen:  ts,
			Hits:      1,
			IsActive:  true,
		}
		detail.ActiveIPs = append(detail.ActiveIPs, row)
		detail.IPs = append(detail.IPs, row)
	}
	sort.Slice(detail.ActiveIPs, func(i, j int) bool {
		if detail.ActiveIPs[i].LastSeen != detail.ActiveIPs[j].LastSeen {
			return detail.ActiveIPs[i].LastSeen > detail.ActiveIPs[j].LastSeen
		}
		return detail.ActiveIPs[i].Hits > detail.ActiveIPs[j].Hits
	})
	sort.Slice(detail.IPs, func(i, j int) bool {
		if detail.IPs[i].LastSeen != detail.IPs[j].LastSeen {
			return detail.IPs[i].LastSeen > detail.IPs[j].LastSeen
		}
		return detail.IPs[i].Hits > detail.IPs[j].Hits
	})
	detail.ActiveIPCount = len(detail.ActiveIPs)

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
		DayStart:      startSec,
		DayEnd:        endSec,
		BucketSeconds: displayBucketSeconds,
		DayUp:         dayUp,
		DayDown:       dayDown,
		PeakUpBps:     peakUp,
		PeakDownBps:   peakDown,
		Points:        points,
	}, nil
}

func isPureIPTarget(domain string) bool {
	host, _ := splitHostPortLoose(domain)
	return net.ParseIP(host) != nil
}

func (s *Store) GetClientDomains(email, date, query, outbound, tag string, hideIP bool, limit int) (*DomainListResponse, error) {
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	if date == "" {
		date = "all"
	}
	tag = strings.TrimSpace(strings.ToLower(tag))
	out := &DomainListResponse{
		Email:     email,
		Date:      date,
		TagCounts: make(map[string]int64),
		Domains:   []DomainStatRow{},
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

	querySQL := `SELECT domain, outbound, MAX(proto) AS proto, SUM(hits) AS total_hits, MIN(first_seen), MAX(last_seen)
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
		if err := rows.Scan(&row.Domain, &row.Outbound, &row.Proto, &row.Hits, &row.FirstSeen, &row.LastSeen); err != nil {
			return nil, err
		}
		if hideIP && isPureIPTarget(row.Domain) {
			continue
		}
		row.Tags = ClassifyDomainTags(row.Domain, row.Outbound, row.Proto)
		if len(row.Tags) == 0 {
			out.TagCounts["unclassified"] += row.Hits
		} else {
			for _, t := range row.Tags {
				out.TagCounts[t] += row.Hits
			}
		}
		if tag != "" {
			if tag == "unclassified" {
				if len(row.Tags) != 0 {
					continue
				}
			} else if !hasTag(row.Tags, tag) {
				continue
			}
		}
		out.Total++
		out.TotalHits += row.Hits
		if len(out.Domains) < limit {
			out.Domains = append(out.Domains, row)
		}
	}
	return out, rows.Err()
}

func (s *Store) GetClientDomainStats(email, domain string) (*DomainDetailStatsResponse, error) {
	out := &DomainDetailStatsResponse{
		Email:  email,
		Domain: domain,
		Daily:  []DomainDailyDetailRow{},
	}
	rows, err := s.db.Query(`SELECT date, hits, first_seen, last_seen, hour_hits
		FROM daily_domain_stats
		WHERE email = ? AND domain = ?
		ORDER BY date ASC`, email, domain)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byDate := make(map[string]*DomainDailyDetailRow)
	var dates []string
	for rows.Next() {
		var dt, hourRaw string
		var hits, firstSeen, lastSeen int64
		if err := rows.Scan(&dt, &hits, &firstSeen, &lastSeen, &hourRaw); err != nil {
			return nil, err
		}
		hrs := parseHourHits(hourRaw)
		if strings.TrimSpace(hourRaw) != "" {
			out.HasHourlyData = true
		}
		item, ok := byDate[dt]
		if !ok {
			item = &DomainDailyDetailRow{
				Date:      dt,
				Hits:      hits,
				FirstSeen: firstSeen,
				LastSeen:  lastSeen,
				Hours:     hrs,
			}
			byDate[dt] = item
			dates = append(dates, dt)
		} else {
			item.Hits += hits
			if firstSeen > 0 && (item.FirstSeen == 0 || firstSeen < item.FirstSeen) {
				item.FirstSeen = firstSeen
			}
			if lastSeen > item.LastSeen {
				item.LastSeen = lastSeen
			}
			for hr := 0; hr < 24; hr++ {
				item.Hours[hr] += hrs[hr]
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sort.Strings(dates)
	for _, dt := range dates {
		item := byDate[dt]
		out.Daily = append(out.Daily, *item)
		out.TotalHits += item.Hits
		out.ActiveDays++
		if item.FirstSeen > 0 && (out.FirstSeen == 0 || item.FirstSeen < out.FirstSeen) {
			out.FirstSeen = item.FirstSeen
		}
		if item.LastSeen > out.LastSeen {
			out.LastSeen = item.LastSeen
		}
		// Compute weekday index: 0=Mon .. 6=Sun
		wdIdx := -1
		if parsed, err := time.ParseInLocation("2006-01-02", dt, s.loc); err == nil {
			wdIdx = (int(parsed.Weekday()) + 6) % 7
		}
		for hr := 0; hr < 24; hr++ {
			if item.Hours[hr] > 0 {
				out.HourlyTotals[hr] += item.Hours[hr]
				if wdIdx >= 0 && wdIdx < 7 {
					out.WeekdayHourly[wdIdx][hr] += item.Hours[hr]
				}
			}
		}
	}
	return out, nil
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

	domRows, err := s.db.Query(`SELECT email, domain, outbound, MAX(proto) AS proto, SUM(hits) AS total_hits, MAX(last_seen)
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
		if err := domRows.Scan(&m.Email, &m.Domain, &m.Outbound, &m.Proto, &m.Hits, &m.LastSeen); err != nil {
			_ = domRows.Close()
			return nil, err
		}
		m.Tags = ClassifyDomainTags(m.Domain, m.Outbound, m.Proto)
		res.Domains = append(res.Domains, m)
	}
	_ = domRows.Close()
	return res, nil
}
