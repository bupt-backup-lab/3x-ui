package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"
)

// PanelClient is the subset of XUIClient needed for daily quota enforcement.
type PanelClient interface {
	BulkDisable(ctx context.Context, emails []string) (*BulkSetEnableResult, error)
	BulkEnable(ctx context.Context, emails []string) (*BulkSetEnableResult, error)
}

type QuotaRule struct {
	ScopeType  string `json:"scopeType"` // "group" | "client"
	ScopeKey   string `json:"scopeKey"`
	LimitBytes int64  `json:"limitBytes"`
	UpdatedAt  int64  `json:"updatedAt"`
}

type DailyQuotaPauseRow struct {
	Email      string `json:"email"`
	PausedDate string `json:"pausedDate"`
	UsedBytes  int64  `json:"usedBytes"`
	LimitBytes int64  `json:"limitBytes"`
	PausedAt   int64  `json:"pausedAt"`
}

type QuotaConfigResponse struct {
	MasterEnabled          bool                 `json:"masterEnabled"`
	Enabled                bool                 `json:"enabled"`
	IncludeMultiplier      bool                 `json:"includeMultiplier"`
	ShowDailyOnSub         bool                 `json:"showDailyOnSub"`
	DefaultDailyQuotaBytes int64                `json:"defaultDailyQuotaBytes"`
	LastReconcileAt        int64                `json:"lastReconcileAt,omitempty"`
	LastReconcileError     string               `json:"lastReconcileError,omitempty"`
	LastReconcileSummary   string               `json:"lastReconcileSummary,omitempty"`
	GroupRules             []QuotaRule          `json:"groupRules"`
	ClientRules            []QuotaRule          `json:"clientRules"`
	ActivePauses           []DailyQuotaPauseRow `json:"activePauses"`
}

type SubNoticeRow struct {
	ID        int64  `json:"id"`
	ScopeType string `json:"scopeType"` // "global" | "group" | "client"
	ScopeKey  string `json:"scopeKey"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	Enabled   bool   `json:"enabled"`
	Pinned    bool   `json:"pinned"`
	SortOrder int    `json:"sortOrder"`
	UpdatedAt int64  `json:"updatedAt"`
}

type PublicNoticeItem struct {
	ID        int64  `json:"id"`
	Title     string `json:"title"`
	Content   string `json:"content"`
	UpdatedAt int64  `json:"updatedAt"`
}

type PublicSubInfoResponse struct {
	Found              bool               `json:"found"`
	TodayUp            int64              `json:"todayUp"`
	TodayDown          int64              `json:"todayDown"`
	TodayBytes         int64              `json:"todayBytes"`
	DailyLimitBytes    int64              `json:"dailyLimitBytes"`
	Enabled            bool               `json:"enabled"`
	PausedByDailyQuota bool               `json:"pausedByDailyQuota"`
	PausedDate         string             `json:"pausedDate,omitempty"`
	ResetAt            int64              `json:"resetAt"`
	Timezone           string             `json:"timezone"`
	CooldownSeconds    int                `json:"cooldownSeconds,omitempty"`
	Notices            []PublicNoticeItem `json:"notices"`
}

type QuotaContext struct {
	Enabled           bool
	IncludeMultiplier bool
	ShowDailyOnSub    bool
	DefaultLimitBytes int64
	GroupRules        map[string]int64
	ClientRules       map[string]int64
	Pauses            map[string]DailyQuotaPauseRow
}

func (q *QuotaContext) Resolve(email, group string) (int64, string) {
	if q == nil {
		return 0, ""
	}
	if v, ok := q.ClientRules[email]; ok {
		return v, "client"
	}
	if group != "" {
		if v, ok := q.GroupRules[group]; ok {
			return v, "group"
		}
	}
	if q.DefaultLimitBytes > 0 {
		return q.DefaultLimitBytes, "default"
	}
	return 0, ""
}

type ReconcileResult struct {
	Reenabled []string
	Disabled  []string
}

func (s *Store) SeedDailyQuotaDefaults(defaultBytes int64) error {
	if defaultBytes < 0 {
		return nil
	}
	now := time.Now().Unix()
	if _, err := s.db.Exec(
		`INSERT OR IGNORE INTO monitor_settings (key, value, updated_at) VALUES ('default_daily_quota_bytes', ?, ?)`,
		strconv.FormatInt(defaultBytes, 10),
		now,
	); err != nil {
		return err
	}
	if defaultBytes > 0 {
		if _, err := s.db.Exec(
			`INSERT OR IGNORE INTO monitor_settings (key, value, updated_at) VALUES ('daily_quota_enabled', '1', ?)`,
			now,
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) loadQuotaContext() (*QuotaContext, error) {
	qctx := &QuotaContext{
		Enabled:           false,
		IncludeMultiplier: true,
		ShowDailyOnSub:    false,
		GroupRules:        make(map[string]int64),
		ClientRules:       make(map[string]int64),
		Pauses:            make(map[string]DailyQuotaPauseRow),
	}

	sRows, err := s.db.Query(`SELECT key, value FROM monitor_settings WHERE key IN ('daily_quota_enabled', 'default_daily_quota_bytes', 'quota_include_multiplier', 'quota_show_on_sub')`)
	if err != nil {
		return qctx, err
	}
	for sRows.Next() {
		var k, v string
		if sRows.Scan(&k, &v) == nil {
			switch k {
			case "daily_quota_enabled":
				qctx.Enabled = v == "1" || strings.EqualFold(v, "true")
			case "quota_include_multiplier":
				qctx.IncludeMultiplier = !(v == "0" || strings.EqualFold(v, "false"))
			case "quota_show_on_sub":
				qctx.ShowDailyOnSub = v == "1" || strings.EqualFold(v, "true")
			case "default_daily_quota_bytes":
				if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n >= 0 {
					qctx.DefaultLimitBytes = n
				}
			}
		}
	}
	_ = sRows.Close()

	rRows, err := s.db.Query(`SELECT scope_type, scope_key, limit_bytes FROM daily_quota_rules`)
	if err != nil {
		return qctx, err
	}
	for rRows.Next() {
		var st, sk string
		var lb int64
		if rRows.Scan(&st, &sk, &lb) == nil {
			if lb < 0 {
				lb = 0
			}
			switch st {
			case "group":
				qctx.GroupRules[sk] = lb
			case "client":
				qctx.ClientRules[sk] = lb
			}
		}
	}
	_ = rRows.Close()

	pRows, err := s.db.Query(`SELECT email, paused_date, used_bytes, limit_bytes, paused_at FROM daily_quota_pauses`)
	if err != nil {
		return qctx, err
	}
	for pRows.Next() {
		var p DailyQuotaPauseRow
		if pRows.Scan(&p.Email, &p.PausedDate, &p.UsedBytes, &p.LimitBytes, &p.PausedAt) == nil {
			qctx.Pauses[p.Email] = p
		}
	}
	_ = pRows.Close()
	return qctx, nil
}

func (s *Store) GetQuotaConfig(masterEnabled bool) (*QuotaConfigResponse, error) {
	qctx, err := s.loadQuotaContext()
	if err != nil {
		return nil, err
	}
	resp := &QuotaConfigResponse{
		MasterEnabled:          masterEnabled,
		Enabled:                qctx.Enabled,
		IncludeMultiplier:      qctx.IncludeMultiplier,
		ShowDailyOnSub:         qctx.ShowDailyOnSub,
		DefaultDailyQuotaBytes: qctx.DefaultLimitBytes,
		GroupRules:             []QuotaRule{},
		ClientRules:            []QuotaRule{},
		ActivePauses:           []DailyQuotaPauseRow{},
	}
	s.mu.RLock()
	resp.LastReconcileAt = s.lastQuotaAt
	resp.LastReconcileError = s.lastQuotaErr
	resp.LastReconcileSummary = s.lastQuotaSummary
	s.mu.RUnlock()

	rRows, err := s.db.Query(`SELECT scope_type, scope_key, limit_bytes, updated_at FROM daily_quota_rules ORDER BY scope_type ASC, scope_key ASC`)
	if err != nil {
		return nil, err
	}
	for rRows.Next() {
		var r QuotaRule
		if rRows.Scan(&r.ScopeType, &r.ScopeKey, &r.LimitBytes, &r.UpdatedAt) == nil {
			if r.ScopeType == "group" {
				resp.GroupRules = append(resp.GroupRules, r)
			} else if r.ScopeType == "client" {
				resp.ClientRules = append(resp.ClientRules, r)
			}
		}
	}
	_ = rRows.Close()

	for _, p := range qctx.Pauses {
		resp.ActivePauses = append(resp.ActivePauses, p)
	}
	sort.Slice(resp.ActivePauses, func(i, j int) bool {
		if resp.ActivePauses[i].PausedAt != resp.ActivePauses[j].PausedAt {
			return resp.ActivePauses[i].PausedAt > resp.ActivePauses[j].PausedAt
		}
		return resp.ActivePauses[i].Email < resp.ActivePauses[j].Email
	})
	return resp, nil
}

func (s *Store) SetQuotaSettings(enabled *bool, defaultLimitBytes *int64, extraFlags ...*bool) error {
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(`INSERT INTO monitor_settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	if enabled != nil {
		val := "0"
		if *enabled {
			val = "1"
		}
		if _, err := stmt.Exec("daily_quota_enabled", val, now); err != nil {
			return err
		}
	}
	if defaultLimitBytes != nil {
		lb := *defaultLimitBytes
		if lb < 0 {
			lb = 0
		}
		if _, err := stmt.Exec("default_daily_quota_bytes", strconv.FormatInt(lb, 10), now); err != nil {
			return err
		}
	}
	if len(extraFlags) >= 1 && extraFlags[0] != nil {
		val := "0"
		if *extraFlags[0] {
			val = "1"
		}
		if _, err := stmt.Exec("quota_include_multiplier", val, now); err != nil {
			return err
		}
	}
	if len(extraFlags) >= 2 && extraFlags[1] != nil {
		val := "0"
		if *extraFlags[1] {
			val = "1"
		}
		if _, err := stmt.Exec("quota_show_on_sub", val, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpsertQuotaRule(scopeType, scopeKey string, limitBytes int64) error {
	scopeType = strings.TrimSpace(scopeType)
	scopeKey = strings.TrimSpace(scopeKey)
	if scopeType != "group" && scopeType != "client" {
		return fmt.Errorf("invalid scopeType %q", scopeType)
	}
	if scopeKey == "" {
		return fmt.Errorf("scopeKey is required")
	}
	if limitBytes < 0 {
		limitBytes = 0
	}
	_, err := s.db.Exec(
		`INSERT INTO daily_quota_rules (scope_type, scope_key, limit_bytes, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(scope_type, scope_key) DO UPDATE SET limit_bytes=excluded.limit_bytes, updated_at=excluded.updated_at`,
		scopeType, scopeKey, limitBytes, time.Now().Unix(),
	)
	return err
}

func (s *Store) DeleteQuotaRule(scopeType, scopeKey string) error {
	scopeType = strings.TrimSpace(scopeType)
	scopeKey = strings.TrimSpace(scopeKey)
	if scopeType != "group" && scopeType != "client" {
		return fmt.Errorf("invalid scopeType %q", scopeType)
	}
	if scopeKey == "" {
		return fmt.Errorf("scopeKey is required")
	}
	_, err := s.db.Exec(`DELETE FROM daily_quota_rules WHERE scope_type = ? AND scope_key = ?`, scopeType, scopeKey)
	return err
}

func (s *Store) migrateSubNoticesV2() error {
	rows, err := s.db.Query(`PRAGMA table_info(sub_notices)`)
	if err != nil {
		return err
	}
	hasID := false
	hasPinned := false
	hasSortOrder := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt any
		if scanErr := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); scanErr == nil {
			switch name {
			case "id":
				hasID = true
			case "pinned":
				hasPinned = true
			case "sort_order":
				hasSortOrder = true
			}
		}
	}
	_ = rows.Close()

	if hasID {
		if !hasPinned {
			if _, err := s.db.Exec(`ALTER TABLE sub_notices ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0;`); err != nil {
				return fmt.Errorf("alter sub_notices add pinned: %w", err)
			}
		}
		if !hasSortOrder {
			if _, err := s.db.Exec(`ALTER TABLE sub_notices ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0;`); err != nil {
				return fmt.Errorf("alter sub_notices add sort_order: %w", err)
			}
			_, _ = s.db.Exec(`UPDATE sub_notices SET sort_order = id * 10 WHERE sort_order = 0;`)
		}
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	steps := []string{
		`CREATE TABLE sub_notices_v2 (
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
		`INSERT INTO sub_notices_v2 (scope_type, scope_key, title, content, enabled, pinned, sort_order, updated_at)
		 SELECT scope_type, scope_key, title, content, enabled, 0, rowid * 10, updated_at FROM sub_notices;`,
		`DROP TABLE sub_notices;`,
		`ALTER TABLE sub_notices_v2 RENAME TO sub_notices;`,
	}
	for _, st := range steps {
		if _, err := tx.Exec(st); err != nil {
			return fmt.Errorf("migrate sub_notices v2: %w", err)
		}
	}
	return tx.Commit()
}

func (s *Store) ListSubNotices() ([]SubNoticeRow, error) {
	rows, err := s.db.Query(`SELECT id, scope_type, scope_key, title, content, enabled, pinned, sort_order, updated_at
		FROM sub_notices
		ORDER BY CASE scope_type WHEN 'global' THEN 0 WHEN 'group' THEN 1 ELSE 2 END ASC,
		         scope_key ASC, sort_order ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := []SubNoticeRow{}
	for rows.Next() {
		var r SubNoticeRow
		var en, pin int
		if err := rows.Scan(&r.ID, &r.ScopeType, &r.ScopeKey, &r.Title, &r.Content, &en, &pin, &r.SortOrder, &r.UpdatedAt); err != nil {
			return nil, err
		}
		r.Enabled = en != 0
		r.Pinned = pin != 0
		list = append(list, r)
	}
	return list, rows.Err()
}

func (s *Store) UpsertSubNotice(id int64, scopeType, scopeKey, title, content string, enabled, pinned bool) error {
	scopeType = strings.TrimSpace(scopeType)
	scopeKey = strings.TrimSpace(scopeKey)
	switch scopeType {
	case "global":
		scopeKey = ""
	case "group", "client":
		if scopeKey == "" {
			return fmt.Errorf("scopeKey is required for %s notice", scopeType)
		}
	default:
		return fmt.Errorf("invalid scopeType %q", scopeType)
	}
	en := 0
	if enabled {
		en = 1
	}
	pin := 0
	if pinned {
		pin = 1
	}
	now := time.Now().Unix()
	if id > 0 {
		var oldScopeType, oldScopeKey string
		var oldSortOrder int
		if err := s.db.QueryRow(`SELECT scope_type, scope_key, sort_order FROM sub_notices WHERE id = ?`, id).Scan(&oldScopeType, &oldScopeKey, &oldSortOrder); err != nil {
			if err == sql.ErrNoRows {
				return fmt.Errorf("notice %d not found", id)
			}
			return err
		}
		sortOrder := oldSortOrder
		if oldScopeType != scopeType || oldScopeKey != scopeKey {
			var maxOrder int
			_ = s.db.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM sub_notices WHERE scope_type = ? AND scope_key = ?`, scopeType, scopeKey).Scan(&maxOrder)
			sortOrder = maxOrder + 10
		}
		res, err := s.db.Exec(
			`UPDATE sub_notices SET scope_type=?, scope_key=?, title=?, content=?, enabled=?, pinned=?, sort_order=?, updated_at=? WHERE id=?`,
			scopeType, scopeKey, strings.TrimSpace(title), strings.TrimSpace(content), en, pin, sortOrder, now, id,
		)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 0 {
			return fmt.Errorf("notice %d not found", id)
		}
		return nil
	}

	var maxOrder int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(sort_order), 0) FROM sub_notices WHERE scope_type = ? AND scope_key = ?`, scopeType, scopeKey).Scan(&maxOrder)
	sortOrder := maxOrder + 10
	_, err := s.db.Exec(
		`INSERT INTO sub_notices (scope_type, scope_key, title, content, enabled, pinned, sort_order, updated_at) VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
		scopeType, scopeKey, strings.TrimSpace(title), strings.TrimSpace(content), en, sortOrder, now,
	)
	return err
}

func (s *Store) ReorderSubNotices(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE sub_notices SET sort_order = ? WHERE id = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, id := range ids {
		if id <= 0 {
			continue
		}
		if _, err := stmt.Exec((i+1)*10, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DeleteSubNotice(id int64, scopeType, scopeKey string) error {
	if id > 0 {
		_, err := s.db.Exec(`DELETE FROM sub_notices WHERE id = ?`, id)
		return err
	}
	scopeType = strings.TrimSpace(scopeType)
	scopeKey = strings.TrimSpace(scopeKey)
	if scopeType == "global" {
		scopeKey = ""
	}
	_, err := s.db.Exec(`DELETE FROM sub_notices WHERE scope_type = ? AND scope_key = ?`, scopeType, scopeKey)
	return err
}

func (s *Store) GetPublicSubInfo(subID string, now time.Time) (*PublicSubInfoResponse, error) {
	subID = strings.TrimSpace(subID)
	nowLocal := now.In(s.loc)
	todayStr := nowLocal.Format("2006-01-02")
	nextMidnight := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day()+1, 0, 0, 0, 0, s.loc).Unix()

	resp := &PublicSubInfoResponse{
		Found:    false,
		ResetAt:  nextMidnight,
		Timezone: s.loc.String(),
		Notices:  []PublicNoticeItem{},
	}
	if subID == "" {
		return resp, nil
	}

	rows, err := s.db.Query(`
		SELECT
			t.email, t.client_group, t.enabled,
			COALESCE(d.up, 0), COALESCE(d.down, 0),
			MAX(COALESCE(d.billed_up, 0), COALESCE(d.up, 0)),
			MAX(COALESCE(d.billed_down, 0), COALESCE(d.down, 0))
		FROM client_totals t
		LEFT JOIN daily_traffic d ON d.email = t.email AND d.date = ?
		WHERE t.sub_id = ?
		ORDER BY t.email ASC`, todayStr, subID)
	if err != nil {
		return nil, err
	}
	type subClientRow struct {
		email      string
		group      string
		enabled    bool
		todayUp    int64
		todayDown  int64
		billedUp   int64
		billedDown int64
	}
	var matched []subClientRow
	for rows.Next() {
		var r subClientRow
		var en int
		if err := rows.Scan(&r.email, &r.group, &en, &r.todayUp, &r.todayDown, &r.billedUp, &r.billedDown); err != nil {
			_ = rows.Close()
			return nil, err
		}
		r.enabled = en != 0
		matched = append(matched, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	if len(matched) == 0 {
		return resp, nil
	}

	resp.Found = true
	qctx, _ := s.loadQuotaContext()
	var maxLimit int64
	groupSet := make(map[string]bool)
	emailSet := make(map[string]bool)
	for _, r := range matched {
		if r.enabled {
			resp.Enabled = true
		}
		if r.group != "" {
			groupSet[r.group] = true
		}
		emailSet[r.email] = true
		if qctx.ShowDailyOnSub {
			if qctx.IncludeMultiplier {
				resp.TodayUp += r.billedUp
				resp.TodayDown += r.billedDown
			} else {
				resp.TodayUp += r.todayUp
				resp.TodayDown += r.todayDown
			}
			lim, _ := qctx.Resolve(r.email, r.group)
			if lim > maxLimit {
				maxLimit = lim
			} else if lim > 0 && maxLimit == 0 {
				maxLimit = lim
			}
			if qctx.Enabled {
				if p, ok := qctx.Pauses[r.email]; ok && p.PausedDate == todayStr {
					resp.PausedByDailyQuota = true
					resp.PausedDate = p.PausedDate
				}
			}
		}
	}
	if qctx.ShowDailyOnSub {
		resp.TodayBytes = resp.TodayUp + resp.TodayDown
		if qctx.Enabled {
			resp.DailyLimitBytes = maxLimit
		}
	}

	notices, err := s.ListSubNotices()
	if err == nil {
		for _, n := range notices {
			if !n.Enabled || strings.TrimSpace(n.Content) == "" {
				continue
			}
			matchedScope := false
			switch n.ScopeType {
			case "global":
				matchedScope = true
			case "group":
				matchedScope = groupSet[n.ScopeKey]
			case "client":
				matchedScope = emailSet[n.ScopeKey]
			}
			if matchedScope {
				resp.Notices = append(resp.Notices, PublicNoticeItem{
					ID:        n.ID,
					Title:     n.Title,
					Content:   n.Content,
					UpdatedAt: n.UpdatedAt,
				})
			}
		}
	}
	return resp, nil
}

func (s *Store) markClientsEnabledLocal(emails []string, enabled bool) error {
	if len(emails) == 0 {
		return nil
	}
	enInt := 0
	if enabled {
		enInt = 1
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE client_totals SET enabled = ? WHERE email = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, em := range emails {
		if _, err := stmt.Exec(enInt, em); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	for _, em := range emails {
		if st, ok := s.clientCache[em]; ok {
			st.enabled = enInt
			s.clientCache[em] = st
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *Store) deleteDailyQuotaPauses(emails []string) error {
	if len(emails) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`DELETE FROM daily_quota_pauses WHERE email = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, em := range emails {
		if _, err := stmt.Exec(em); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) upsertDailyQuotaPauses(rows []DailyQuotaPauseRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`INSERT INTO daily_quota_pauses (email, paused_date, used_bytes, limit_bytes, paused_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(email) DO UPDATE SET
			paused_date=excluded.paused_date,
			used_bytes=excluded.used_bytes,
			limit_bytes=excluded.limit_bytes,
			paused_at=excluded.paused_at`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.Exec(r.Email, r.PausedDate, r.UsedBytes, r.LimitBytes, r.PausedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) recordQuotaStatus(ts int64, err error, summary string) {
	s.mu.Lock()
	s.lastQuotaAt = ts
	if err != nil {
		s.lastQuotaErr = err.Error()
	} else {
		s.lastQuotaErr = ""
	}
	s.lastQuotaSummary = summary
	s.mu.Unlock()
}

// ReconcileDailyQuotas enforces daily traffic limits against 3x-ui:
//   - Re-enables clients paused on an earlier local date (midnight rollover).
//   - Re-enables clients paused today if an admin raised/cleared their daily quota.
//   - Disables enabled clients whose todayUp + todayDown reached their daily limit.
func (s *Store) ReconcileDailyQuotas(ctx context.Context, now time.Time, masterEnabled bool, panel PanelClient) (res *ReconcileResult, retErr error) {
	res = &ReconcileResult{}
	if !masterEnabled || panel == nil {
		return res, nil
	}
	qctx, err := s.loadQuotaContext()
	if err != nil {
		s.recordQuotaStatus(now.Unix(), err, "")
		return res, err
	}
	if !qctx.Enabled {
		return res, nil
	}
	defer func() {
		if retErr != nil {
			s.recordQuotaStatus(now.Unix(), retErr, "")
		} else {
			summary := fmt.Sprintf("正常检查完成（停用 %d 人，恢复 %d 人）", len(res.Disabled), len(res.Reenabled))
			if len(res.Disabled) > 0 || len(res.Reenabled) > 0 {
				summary = fmt.Sprintf("停用 %d 人 %v，恢复 %d 人 %v", len(res.Disabled), res.Disabled, len(res.Reenabled), res.Reenabled)
			}
			s.recordQuotaStatus(now.Unix(), nil, summary)
		}
	}()

	nowLocal := now.In(s.loc)
	todayStr := nowLocal.Format("2006-01-02")

	// Load current client state + today's usage from SQLite.
	type clientDailyRow struct {
		email     string
		group     string
		enabled   bool
		todayUsed int64
	}
	qRows, err := s.db.Query(`
		SELECT
			t.email, t.client_group, t.enabled,
			COALESCE(d.up, 0) + COALESCE(d.down, 0),
			MAX(COALESCE(d.billed_up, 0), COALESCE(d.up, 0)) + MAX(COALESCE(d.billed_down, 0), COALESCE(d.down, 0))
		FROM client_totals t
		LEFT JOIN daily_traffic d ON d.email = t.email AND d.date = ?`, todayStr)
	if err != nil {
		return res, err
	}
	clients := make(map[string]clientDailyRow)
	for qRows.Next() {
		var r clientDailyRow
		var en int
		var rawUsed, billedUsed int64
		if err := qRows.Scan(&r.email, &r.group, &en, &rawUsed, &billedUsed); err != nil {
			_ = qRows.Close()
			return res, err
		}
		r.enabled = en != 0
		if qctx.IncludeMultiplier {
			r.todayUsed = billedUsed
		} else {
			r.todayUsed = rawUsed
		}
		clients[r.email] = r
	}
	if err := qRows.Err(); err != nil {
		_ = qRows.Close()
		return res, err
	}
	_ = qRows.Close()

	// 1. Collect emails to re-enable: stale-day pauses OR same-day pauses where limit was raised/removed.
	var toEnable []string
	for email, pause := range qctx.Pauses {
		if pause.PausedDate != todayStr {
			toEnable = append(toEnable, email)
			continue
		}
		c, exists := clients[email]
		if !exists {
			toEnable = append(toEnable, email)
			continue
		}
		limit, _ := qctx.Resolve(email, c.group)
		if limit == 0 || c.todayUsed < limit {
			toEnable = append(toEnable, email)
		}
	}
	sort.Strings(toEnable)

	if len(toEnable) > 0 {
		enableRes, err := panel.BulkEnable(ctx, toEnable)
		if err != nil {
			return res, fmt.Errorf("bulkEnable failed: %w", err)
		}
		skippedMap := make(map[string]string)
		if enableRes != nil {
			for _, sk := range enableRes.Skipped {
				skippedMap[sk.Email] = sk.Reason
				log.Printf("daily quota re-enable skipped for %s: %s", sk.Email, sk.Reason)
			}
		}
		var enabledOK []string
		for _, em := range toEnable {
			if _, skipped := skippedMap[em]; !skipped {
				enabledOK = append(enabledOK, em)
				if c, ok := clients[em]; ok {
					c.enabled = true
					clients[em] = c
				}
			}
		}
		// Clear all processed pauses (including skipped depleted/expired/missing clients so we don't loop forever).
		if err := s.deleteDailyQuotaPauses(toEnable); err != nil {
			return res, err
		}
		_ = s.markClientsEnabledLocal(enabledOK, true)
		res.Reenabled = enabledOK
		if len(enabledOK) > 0 {
			log.Printf("daily quota auto-reenabled %d client(s): %v", len(enabledOK), enabledOK)
		}
	}

	// 2. Collect enabled clients whose today's traffic reached their daily limit.
	var toDisable []string
	pendingPauses := make(map[string]DailyQuotaPauseRow)
	for _, c := range clients {
		if !c.enabled {
			continue
		}
		limit, _ := qctx.Resolve(c.email, c.group)
		if limit > 0 && c.todayUsed >= limit {
			toDisable = append(toDisable, c.email)
			pendingPauses[c.email] = DailyQuotaPauseRow{
				Email:      c.email,
				PausedDate: todayStr,
				UsedBytes:  c.todayUsed,
				LimitBytes: limit,
				PausedAt:   now.Unix(),
			}
		}
	}
	sort.Strings(toDisable)

	if len(toDisable) > 0 {
		disableRes, err := panel.BulkDisable(ctx, toDisable)
		if err != nil {
			return res, fmt.Errorf("bulkDisable failed: %w", err)
		}
		skippedMap := make(map[string]string)
		if disableRes != nil {
			for _, sk := range disableRes.Skipped {
				skippedMap[sk.Email] = sk.Reason
				log.Printf("daily quota disable skipped for %s: %s", sk.Email, sk.Reason)
			}
		}
		var disabledOK []string
		var pauseRows []DailyQuotaPauseRow
		for _, em := range toDisable {
			if reason, skipped := skippedMap[em]; skipped && strings.Contains(strings.ToLower(reason), "not found") {
				continue
			}
			disabledOK = append(disabledOK, em)
			pauseRows = append(pauseRows, pendingPauses[em])
		}
		if err := s.upsertDailyQuotaPauses(pauseRows); err != nil {
			return res, err
		}
		_ = s.markClientsEnabledLocal(disabledOK, false)
		res.Disabled = disabledOK
		if len(disabledOK) > 0 {
			log.Printf("daily quota auto-disabled %d client(s) on %s: %v", len(disabledOK), todayStr, disabledOK)
		}
	}

	return res, nil
}
