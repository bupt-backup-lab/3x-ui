package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultMultiplierFlushStepBytes   int64   = 5 * 1024 * 1024
	DefaultMultiplierIdleFlushSeconds int64   = 15
	MinIdleMultiplierFlushBytes       int64   = 1
	MaxTrafficMultiplier              float64 = 5.0
)

// MultiplierPanelClient is the subset of XUIClient needed for writing back multiplied traffic.
type MultiplierPanelClient interface {
	UpdateClientTraffic(ctx context.Context, email string, upload, download int64) error
}

type MultiplierRule struct {
	ScopeType     string  `json:"scopeType"` // "group" | "client" | "default"
	ScopeKey      string  `json:"scopeKey"`
	Multiplier    float64 `json:"multiplier"`
	MinCycleBytes int64   `json:"minCycleBytes"`
	MinDailyBytes int64   `json:"minDailyBytes"`
	UpdatedAt     int64   `json:"updatedAt"`
}

type MultiplierStateRow struct {
	Email             string `json:"email"`
	CycleRealUp       int64  `json:"cycleRealUp"`
	CycleRealDown     int64  `json:"cycleRealDown"`
	CycleInjectedUp   int64  `json:"cycleInjectedUp"`
	CycleInjectedDown int64  `json:"cycleInjectedDown"`
	PendingUp         int64  `json:"pendingUp"`
	PendingDown       int64  `json:"pendingDown"`
	TotalInjectedUp   int64  `json:"totalInjectedUp"`
	TotalInjectedDown int64  `json:"totalInjectedDown"`
	LastFlushAt       int64  `json:"lastFlushAt"`
	LastTrafficAt     int64  `json:"lastTrafficAt"`
	LastResetCount    int    `json:"lastResetCount"`
	UpdatedAt         int64  `json:"updatedAt"`
}

type MultiplierConfigResponse struct {
	MasterEnabled        bool                 `json:"masterEnabled"`
	Enabled              bool                 `json:"enabled"`
	DefaultMultiplier    float64              `json:"defaultMultiplier"`
	DefaultMinCycleBytes int64                `json:"defaultMinCycleBytes"`
	DefaultMinDailyBytes int64                `json:"defaultMinDailyBytes"`
	FlushStepBytes       int64                `json:"flushStepBytes"`
	IdleFlushSeconds     int64                `json:"idleFlushSeconds"`
	LastFlushAt          int64                `json:"lastFlushAt,omitempty"`
	LastFlushError       string               `json:"lastFlushError,omitempty"`
	LastFlushSummary     string               `json:"lastFlushSummary,omitempty"`
	GroupRules           []MultiplierRule     `json:"groupRules"`
	ClientRules          []MultiplierRule     `json:"clientRules"`
	PendingStates        []MultiplierStateRow `json:"pendingStates"`
}

type MultiplierFlushResult struct {
	Flushed []string `json:"flushed"`
	Skipped []string `json:"skipped,omitempty"`
	Errors  []string `json:"errors,omitempty"`
}

type MultiplierContext struct {
	Enabled          bool
	DefaultRule      MultiplierRule
	GroupRules       map[string]MultiplierRule
	ClientRules      map[string]MultiplierRule
	FlushStepBytes   int64
	IdleFlushSeconds int64
}

func sanitizeMultiplier(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 1.0 {
		return 1.0
	}
	if v > MaxTrafficMultiplier {
		return MaxTrafficMultiplier
	}
	return math.Round(v*1000) / 1000
}

func (m *MultiplierContext) Resolve(email, group string) (MultiplierRule, string) {
	if m == nil {
		return MultiplierRule{Multiplier: 1.0}, ""
	}
	if r, ok := m.ClientRules[email]; ok {
		return r, "client"
	}
	if group != "" {
		if r, ok := m.GroupRules[group]; ok {
			return r, "group"
		}
	}
	if m.DefaultRule.Multiplier > 1.0 {
		return m.DefaultRule, "default"
	}
	return MultiplierRule{Multiplier: 1.0}, ""
}

func (r MultiplierRule) IsActiveAt(cycleRealTotal, dailyRealTotal int64) bool {
	if r.Multiplier <= 1.0 {
		return false
	}
	if r.MinCycleBytes <= 0 && r.MinDailyBytes <= 0 {
		return true
	}
	if r.MinCycleBytes > 0 && cycleRealTotal >= r.MinCycleBytes {
		return true
	}
	if r.MinDailyBytes > 0 && dailyRealTotal >= r.MinDailyBytes {
		return true
	}
	return false
}

func thresholdCrossFraction(prev, curr, threshold, delta int64) float64 {
	if threshold <= 0 {
		return 1.0
	}
	if curr <= threshold || delta <= 0 {
		return 0
	}
	if prev >= threshold {
		return 1.0
	}
	f := float64(curr-threshold) / float64(delta)
	if f < 0 {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

func multiplierEligibleFraction(rule MultiplierRule, prevCycleReal, currCycleReal, prevDaily, currDaily, deltaTotal int64) float64 {
	if rule.Multiplier <= 1.0 || deltaTotal <= 0 {
		return 0
	}
	if rule.MinCycleBytes <= 0 && rule.MinDailyBytes <= 0 {
		return 1.0
	}
	var best float64
	if rule.MinCycleBytes > 0 {
		if f := thresholdCrossFraction(prevCycleReal, currCycleReal, rule.MinCycleBytes, deltaTotal); f > best {
			best = f
		}
	}
	if rule.MinDailyBytes > 0 {
		if f := thresholdCrossFraction(prevDaily, currDaily, rule.MinDailyBytes, deltaTotal); f > best {
			best = f
		}
	}
	return best
}

func (s *Store) SetTrafficMultiplierMasterEnabled(enabled bool) {
	s.mu.Lock()
	s.multiplierMasterEnabled = enabled
	s.mu.Unlock()
}

func (s *Store) isTrafficMultiplierMasterEnabled() bool {
	s.mu.RLock()
	v := s.multiplierMasterEnabled
	s.mu.RUnlock()
	return v
}

func (s *Store) loadMultiplierContext() (*MultiplierContext, error) {
	mctx := &MultiplierContext{
		Enabled:          false,
		DefaultRule:      MultiplierRule{ScopeType: "default", Multiplier: 1.0},
		GroupRules:       make(map[string]MultiplierRule),
		ClientRules:      make(map[string]MultiplierRule),
		FlushStepBytes:   DefaultMultiplierFlushStepBytes,
		IdleFlushSeconds: DefaultMultiplierIdleFlushSeconds,
	}

	sRows, err := s.db.Query(`SELECT key, value FROM monitor_settings WHERE key IN (
		'traffic_multiplier_enabled',
		'multiplier_default_rate',
		'multiplier_default_min_cycle_bytes',
		'multiplier_default_min_daily_bytes',
		'multiplier_flush_step_bytes',
		'multiplier_idle_flush_seconds'
	)`)
	if err != nil {
		return mctx, err
	}
	for sRows.Next() {
		var k, v string
		if sRows.Scan(&k, &v) != nil {
			continue
		}
		trimmed := strings.TrimSpace(v)
		switch k {
		case "traffic_multiplier_enabled":
			mctx.Enabled = trimmed == "1" || strings.EqualFold(trimmed, "true")
		case "multiplier_default_rate":
			if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
				mctx.DefaultRule.Multiplier = sanitizeMultiplier(f)
			}
		case "multiplier_default_min_cycle_bytes":
			if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && n >= 0 {
				mctx.DefaultRule.MinCycleBytes = n
			}
		case "multiplier_default_min_daily_bytes":
			if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && n >= 0 {
				mctx.DefaultRule.MinDailyBytes = n
			}
		case "multiplier_flush_step_bytes":
			if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && n >= 1024*1024 {
				mctx.FlushStepBytes = n
			}
		case "multiplier_idle_flush_seconds":
			if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil && n >= 0 {
				mctx.IdleFlushSeconds = n
			}
		}
	}
	_ = sRows.Close()

	rRows, err := s.db.Query(`SELECT scope_type, scope_key, multiplier, min_cycle_bytes, min_daily_bytes, updated_at FROM traffic_multiplier_rules`)
	if err != nil {
		return mctx, err
	}
	for rRows.Next() {
		var r MultiplierRule
		if rRows.Scan(&r.ScopeType, &r.ScopeKey, &r.Multiplier, &r.MinCycleBytes, &r.MinDailyBytes, &r.UpdatedAt) != nil {
			continue
		}
		r.Multiplier = sanitizeMultiplier(r.Multiplier)
		if r.MinCycleBytes < 0 {
			r.MinCycleBytes = 0
		}
		if r.MinDailyBytes < 0 {
			r.MinDailyBytes = 0
		}
		switch r.ScopeType {
		case "group":
			mctx.GroupRules[r.ScopeKey] = r
		case "client":
			mctx.ClientRules[r.ScopeKey] = r
		}
	}
	_ = rRows.Close()
	return mctx, nil
}

func (s *Store) loadMultiplierStatesMap() (map[string]MultiplierStateRow, error) {
	rows, err := s.db.Query(`SELECT
		email, cycle_real_up, cycle_real_down, cycle_injected_up, cycle_injected_down,
		pending_up, pending_down, total_injected_up, total_injected_down,
		last_flush_at, last_traffic_at, last_reset_count, updated_at
	FROM traffic_multiplier_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]MultiplierStateRow)
	for rows.Next() {
		var r MultiplierStateRow
		if err := rows.Scan(
			&r.Email, &r.CycleRealUp, &r.CycleRealDown, &r.CycleInjectedUp, &r.CycleInjectedDown,
			&r.PendingUp, &r.PendingDown, &r.TotalInjectedUp, &r.TotalInjectedDown,
			&r.LastFlushAt, &r.LastTrafficAt, &r.LastResetCount, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out[r.Email] = r
	}
	return out, rows.Err()
}

func (s *Store) GetMultiplierConfig(masterEnabled bool) (*MultiplierConfigResponse, error) {
	mctx, err := s.loadMultiplierContext()
	if err != nil {
		return nil, err
	}
	resp := &MultiplierConfigResponse{
		MasterEnabled:        masterEnabled,
		Enabled:              mctx.Enabled,
		DefaultMultiplier:    mctx.DefaultRule.Multiplier,
		DefaultMinCycleBytes: mctx.DefaultRule.MinCycleBytes,
		DefaultMinDailyBytes: mctx.DefaultRule.MinDailyBytes,
		FlushStepBytes:       mctx.FlushStepBytes,
		IdleFlushSeconds:     mctx.IdleFlushSeconds,
		GroupRules:           []MultiplierRule{},
		ClientRules:          []MultiplierRule{},
		PendingStates:        []MultiplierStateRow{},
	}
	s.mu.RLock()
	resp.LastFlushAt = s.lastMultAt
	resp.LastFlushError = s.lastMultErr
	resp.LastFlushSummary = s.lastMultSummary
	s.mu.RUnlock()

	for _, r := range mctx.GroupRules {
		resp.GroupRules = append(resp.GroupRules, r)
	}
	sort.Slice(resp.GroupRules, func(i, j int) bool {
		return resp.GroupRules[i].ScopeKey < resp.GroupRules[j].ScopeKey
	})

	for _, r := range mctx.ClientRules {
		resp.ClientRules = append(resp.ClientRules, r)
	}
	sort.Slice(resp.ClientRules, func(i, j int) bool {
		return resp.ClientRules[i].ScopeKey < resp.ClientRules[j].ScopeKey
	})

	pRows, err := s.db.Query(`SELECT
		email, cycle_real_up, cycle_real_down, cycle_injected_up, cycle_injected_down,
		pending_up, pending_down, total_injected_up, total_injected_down,
		last_flush_at, last_traffic_at, last_reset_count, updated_at
	FROM traffic_multiplier_state
	WHERE pending_up > 0 OR pending_down > 0 OR cycle_injected_up > 0 OR cycle_injected_down > 0
	ORDER BY (pending_up + pending_down) DESC, (cycle_injected_up + cycle_injected_down) DESC, email ASC`)
	if err != nil {
		return nil, err
	}
	defer pRows.Close()
	for pRows.Next() {
		var r MultiplierStateRow
		if pRows.Scan(
			&r.Email, &r.CycleRealUp, &r.CycleRealDown, &r.CycleInjectedUp, &r.CycleInjectedDown,
			&r.PendingUp, &r.PendingDown, &r.TotalInjectedUp, &r.TotalInjectedDown,
			&r.LastFlushAt, &r.LastTrafficAt, &r.LastResetCount, &r.UpdatedAt,
		) == nil {
			resp.PendingStates = append(resp.PendingStates, r)
		}
	}
	return resp, pRows.Err()
}

func (s *Store) SetMultiplierSettings(enabled *bool, defaultRate *float64, defaultMinCycleBytes, defaultMinDailyBytes, flushStepBytes, idleFlushSeconds *int64) error {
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
		if _, err := stmt.Exec("traffic_multiplier_enabled", val, now); err != nil {
			return err
		}
	}
	if defaultRate != nil {
		rate := sanitizeMultiplier(*defaultRate)
		if _, err := stmt.Exec("multiplier_default_rate", strconv.FormatFloat(rate, 'f', 3, 64), now); err != nil {
			return err
		}
	}
	if defaultMinCycleBytes != nil {
		v := *defaultMinCycleBytes
		if v < 0 {
			v = 0
		}
		if _, err := stmt.Exec("multiplier_default_min_cycle_bytes", strconv.FormatInt(v, 10), now); err != nil {
			return err
		}
	}
	if defaultMinDailyBytes != nil {
		v := *defaultMinDailyBytes
		if v < 0 {
			v = 0
		}
		if _, err := stmt.Exec("multiplier_default_min_daily_bytes", strconv.FormatInt(v, 10), now); err != nil {
			return err
		}
	}
	if flushStepBytes != nil {
		v := *flushStepBytes
		if v < 1024*1024 {
			v = 1024 * 1024
		}
		if _, err := stmt.Exec("multiplier_flush_step_bytes", strconv.FormatInt(v, 10), now); err != nil {
			return err
		}
	}
	if idleFlushSeconds != nil {
		v := *idleFlushSeconds
		if v < 0 {
			v = 0
		}
		if _, err := stmt.Exec("multiplier_idle_flush_seconds", strconv.FormatInt(v, 10), now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpsertMultiplierRule(scopeType, scopeKey string, multiplier float64, minCycleBytes, minDailyBytes int64) error {
	scopeType = strings.TrimSpace(scopeType)
	scopeKey = strings.TrimSpace(scopeKey)
	if scopeType != "group" && scopeType != "client" {
		return fmt.Errorf("invalid scopeType %q", scopeType)
	}
	if scopeKey == "" {
		return fmt.Errorf("scopeKey is required")
	}
	if math.IsNaN(multiplier) || math.IsInf(multiplier, 0) || multiplier < 1.0 || multiplier > MaxTrafficMultiplier {
		return fmt.Errorf("multiplier must be between 1.0 and %.1f", MaxTrafficMultiplier)
	}
	if minCycleBytes < 0 || minDailyBytes < 0 {
		return fmt.Errorf("threshold bytes must be non-negative")
	}
	cleanRate := sanitizeMultiplier(multiplier)
	now := time.Now().Unix()
	_, err := s.db.Exec(`INSERT INTO traffic_multiplier_rules (scope_type, scope_key, multiplier, min_cycle_bytes, min_daily_bytes, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope_type, scope_key) DO UPDATE SET
			multiplier=excluded.multiplier,
			min_cycle_bytes=excluded.min_cycle_bytes,
			min_daily_bytes=excluded.min_daily_bytes,
			updated_at=excluded.updated_at`,
		scopeType, scopeKey, cleanRate, minCycleBytes, minDailyBytes, now)
	return err
}

func (s *Store) DeleteMultiplierRule(scopeType, scopeKey string) error {
	scopeType = strings.TrimSpace(scopeType)
	scopeKey = strings.TrimSpace(scopeKey)
	if scopeType != "group" && scopeType != "client" {
		return fmt.Errorf("invalid scopeType %q", scopeType)
	}
	if scopeKey == "" {
		return fmt.Errorf("scopeKey is required")
	}
	_, err := s.db.Exec(`DELETE FROM traffic_multiplier_rules WHERE scope_type = ? AND scope_key = ?`, scopeType, scopeKey)
	return err
}

func (s *Store) ClearPendingMultiplier(email string) error {
	email = strings.TrimSpace(email)
	now := time.Now().Unix()
	if email == "" || email == "*" {
		_, err := s.db.Exec(`UPDATE traffic_multiplier_state SET pending_up = 0, pending_down = 0, updated_at = ? WHERE pending_up > 0 OR pending_down > 0`, now)
		return err
	}
	_, err := s.db.Exec(`UPDATE traffic_multiplier_state SET pending_up = 0, pending_down = 0, updated_at = ? WHERE email = ?`, now, email)
	return err
}

func (s *Store) recordMultStatus(ts int64, err error, summary string) {
	s.mu.Lock()
	s.lastMultAt = ts
	if err != nil {
		s.lastMultErr = err.Error()
	} else {
		s.lastMultErr = ""
	}
	s.lastMultSummary = summary
	s.mu.Unlock()
}

// ReconcileMultipliers flushes accumulated multiplier deltas back to 3x-ui using UpdateClientTraffic
// and synchronously advances client_totals.last_raw_up/down so the next poll does not double-count them.
func (s *Store) ReconcileMultipliers(ctx context.Context, now time.Time, masterEnabled bool, snap *TrafficSnapshot, panel MultiplierPanelClient, force bool) (*MultiplierFlushResult, error) {
	res := &MultiplierFlushResult{
		Flushed: []string{},
	}
	if !masterEnabled || panel == nil || snap == nil {
		return res, nil
	}
	mctx, err := s.loadMultiplierContext()
	if err != nil {
		s.recordMultStatus(now.Unix(), err, "")
		return res, err
	}
	if !mctx.Enabled {
		return res, nil
	}

	snapMap := make(map[string]ClientTrafficRow, len(snap.Clients))
	for _, c := range coalesceSnapshotClients(snap.Clients) {
		if c.Email != "" {
			snapMap[c.Email] = c
		}
	}

	pRows, err := s.db.Query(`SELECT
		email, cycle_real_up, cycle_real_down, cycle_injected_up, cycle_injected_down,
		pending_up, pending_down, total_injected_up, total_injected_down,
		last_flush_at, last_traffic_at, last_reset_count, updated_at
	FROM traffic_multiplier_state
	WHERE pending_up > 0 OR pending_down > 0
	ORDER BY email ASC`)
	if err != nil {
		return res, err
	}
	var candidates []MultiplierStateRow
	for pRows.Next() {
		var r MultiplierStateRow
		if err := pRows.Scan(
			&r.Email, &r.CycleRealUp, &r.CycleRealDown, &r.CycleInjectedUp, &r.CycleInjectedDown,
			&r.PendingUp, &r.PendingDown, &r.TotalInjectedUp, &r.TotalInjectedDown,
			&r.LastFlushAt, &r.LastTrafficAt, &r.LastResetCount, &r.UpdatedAt,
		); err != nil {
			_ = pRows.Close()
			return res, err
		}
		candidates = append(candidates, r)
	}
	if err := pRows.Err(); err != nil {
		_ = pRows.Close()
		return res, err
	}
	_ = pRows.Close()

	nowUnix := now.Unix()
	for _, row := range candidates {
		c, ok := snapMap[row.Email]
		if !ok {
			res.Skipped = append(res.Skipped, row.Email+" (not in snapshot)")
			continue
		}
		if !c.Enable {
			res.Skipped = append(res.Skipped, row.Email+" (disabled)")
			continue
		}

		s.mu.RLock()
		st, hasSt := s.clientCache[row.Email]
		s.mu.RUnlock()
		if hasSt && (c.Up < st.lastUp || c.Down < st.lastDown || c.ResetCount != row.LastResetCount) {
			res.Skipped = append(res.Skipped, row.Email+" (counter reset pending sync)")
			continue
		}

		addUp := row.PendingUp
		addDown := row.PendingDown
		if addUp < 0 {
			addUp = 0
		}
		if addDown < 0 {
			addDown = 0
		}
		pendingTotal := addUp + addDown
		if pendingTotal <= 0 {
			continue
		}

		if !force {
			stepReady := pendingTotal >= mctx.FlushStepBytes
			idleReady := mctx.IdleFlushSeconds > 0 && row.LastTrafficAt > 0 &&
				(nowUnix-row.LastTrafficAt) >= mctx.IdleFlushSeconds &&
				pendingTotal >= MinIdleMultiplierFlushBytes
			if !stepReady && !idleReady {
				continue
			}
		}

		targetUp := c.Up + addUp
		targetDown := c.Down + addDown
		if targetUp < c.Up || targetDown < c.Down {
			continue
		}

		if err := panel.UpdateClientTraffic(ctx, row.Email, targetUp, targetDown); err != nil {
			log.Printf("traffic multiplier updateTraffic failed for %s: %v", row.Email, err)
			res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", row.Email, err))
			continue
		}

		tx, err := s.db.Begin()
		if err != nil {
			return res, err
		}
		if _, err := tx.Exec(`UPDATE client_totals SET last_raw_up = ?, last_raw_down = ?, updated_at = ? WHERE email = ?`,
			targetUp, targetDown, nowUnix, row.Email); err != nil {
			_ = tx.Rollback()
			return res, err
		}
		if _, err := tx.Exec(`UPDATE traffic_multiplier_state SET
			pending_up = MAX(0, pending_up - ?),
			pending_down = MAX(0, pending_down - ?),
			cycle_injected_up = cycle_injected_up + ?,
			cycle_injected_down = cycle_injected_down + ?,
			total_injected_up = total_injected_up + ?,
			total_injected_down = total_injected_down + ?,
			last_flush_at = ?,
			updated_at = ?
			WHERE email = ?`,
			addUp, addDown, addUp, addDown, addUp, addDown, nowUnix, nowUnix, row.Email); err != nil {
			_ = tx.Rollback()
			return res, err
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}

		s.mu.Lock()
		if cached, exists := s.clientCache[row.Email]; exists {
			cached.lastUp = targetUp
			cached.lastDown = targetDown
			cached.updatedAt = nowUnix
			s.clientCache[row.Email] = cached
		}
		s.mu.Unlock()

		res.Flushed = append(res.Flushed, row.Email)
		log.Printf("traffic multiplier flushed %s: +up=%d +down=%d -> panel=(%d, %d)", row.Email, addUp, addDown, targetUp, targetDown)
	}

	if len(res.Errors) > 0 {
		s.recordMultStatus(nowUnix, fmt.Errorf("%s", strings.Join(res.Errors, "; ")), fmt.Sprintf("成功 %d 人，失败 %d 人", len(res.Flushed), len(res.Errors)))
	} else if len(res.Flushed) > 0 {
		s.recordMultStatus(nowUnix, nil, fmt.Sprintf("已同步 %d 人 %v", len(res.Flushed), res.Flushed))
	} else if len(candidates) > 0 {
		s.recordMultStatus(nowUnix, nil, fmt.Sprintf("队列待写 %d 人（未达步长 %d MB 或空闲 %ds）", len(candidates), mctx.FlushStepBytes/(1024*1024), mctx.IdleFlushSeconds))
	}

	return res, nil
}
