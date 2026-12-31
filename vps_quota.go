package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	settingVPSQuotaEnabled   = "vps_quota_enabled"
	settingVPSQuotaTotalB    = "vps_quota_total_bytes"
	settingVPSResetDay       = "vps_reset_day"
	settingVPSResetTZ        = "vps_reset_tz"
	settingVPSTrafficDir     = "vps_traffic_direction"
)

type VPSQuotaConfig struct {
	Enabled          bool   `json:"enabled"`
	TotalBytes       int64  `json:"totalBytes"`
	ResetDay         int    `json:"resetDay"`         // 1..31
	ResetTZ          string `json:"resetTz"`          // "UTC" (default), "UTC+8", "local", etc.
	TrafficDirection string `json:"trafficDirection"` // "both" (default), "down", "up", "max"
}

type VPSCycleStatus struct {
	Config           VPSQuotaConfig `json:"config"`
	CycleStart       int64          `json:"cycleStart"`
	CycleEnd         int64          `json:"cycleEnd"`
	CycleStartDate   string         `json:"cycleStartDate"` // local YYYY-MM-DD
	CycleEndDate     string         `json:"cycleEndDate"`   // local YYYY-MM-DD
	UsedUp           int64          `json:"usedUp"`
	UsedDown         int64          `json:"usedDown"`
	UsedBytes        int64          `json:"usedBytes"`
	BilledUp         int64          `json:"billedUp"`
	BilledDown       int64          `json:"billedDown"`
	BilledBytes      int64          `json:"billedBytes"`
	RemainingBytes   int64          `json:"remainingBytes"`
	ElapsedDays      float64        `json:"elapsedDays"`
	RemainingDays    float64        `json:"remainingDays"`
	TotalCycleDays   float64        `json:"totalCycleDays"`
	DailyAvgBytes    float64        `json:"dailyAvgBytes"`
	Recent7dAvgBytes float64        `json:"recent7dAvgBytes"`
	EstDaysLeft      float64        `json:"estDaysLeft"`   // -1 when no traffic yet
	EstDaysLeft7d    float64        `json:"estDaysLeft7d"` // -1 when no traffic yet
	CanLastCycle     bool           `json:"canLastCycle"`
	ProjectedRemain  int64          `json:"projectedRemain"`
	RecommendedDaily int64          `json:"recommendedDaily"`
	PrecisionMode    string         `json:"precisionMode"` // "exact" | "daily"
}

func defaultVPSQuotaConfig() VPSQuotaConfig {
	return VPSQuotaConfig{
		Enabled:          false,
		TotalBytes:       0,
		ResetDay:         1,
		ResetTZ:          "UTC",
		TrafficDirection: "both",
	}
}

func normalizeVPSTrafficDirection(dir string) string {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "down", "out", "egress":
		return "down"
	case "up", "in", "ingress":
		return "up"
	case "max":
		return "max"
	default:
		return "both"
	}
}

func applyTrafficDirection(up, down int64, dir string) int64 {
	switch normalizeVPSTrafficDirection(dir) {
	case "down":
		return down
	case "up":
		return up
	case "max":
		if up > down {
			return up
		}
		return down
	default:
		return up + down
	}
}

func parseResetTimezone(raw string, fallback *time.Location) (*time.Location, string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "utc") || strings.EqualFold(s, "utc+0") || strings.EqualFold(s, "utc-0") || strings.EqualFold(s, "utc+00:00") {
		return time.UTC, "UTC", nil
	}
	if strings.EqualFold(s, "local") {
		if fallback == nil {
			fallback = time.Local
		}
		return fallback, "local", nil
	}
	upper := strings.ToUpper(s)
	if strings.HasPrefix(upper, "UTC+") || strings.HasPrefix(upper, "UTC-") {
		sign := 1
		if upper[3] == '-' {
			sign = -1
		}
		rest := upper[4:]
		var hours, mins int
		if strings.Contains(rest, ":") {
			parts := strings.SplitN(rest, ":", 2)
			h, err1 := strconv.Atoi(parts[0])
			m, err2 := strconv.Atoi(parts[1])
			if err1 != nil || err2 != nil || h < 0 || h > 14 || m < 0 || m >= 60 {
				return nil, "", fmt.Errorf("invalid reset timezone %q", raw)
			}
			hours, mins = h, m
		} else {
			h, err := strconv.Atoi(rest)
			if err != nil || h < 0 || h > 14 {
				return nil, "", fmt.Errorf("invalid reset timezone %q", raw)
			}
			hours = h
		}
		offsetSec := sign * (hours*3600 + mins*60)
		label := fmt.Sprintf("UTC%c%d", upper[3], hours)
		if mins > 0 {
			label = fmt.Sprintf("UTC%c%d:%02d", upper[3], hours, mins)
		}
		if offsetSec == 0 {
			return time.UTC, "UTC", nil
		}
		return time.FixedZone(label, offsetSec), label, nil
	}
	loc, err := time.LoadLocation(s)
	if err != nil {
		return nil, "", fmt.Errorf("invalid reset timezone %q: %w", raw, err)
	}
	return loc, s, nil
}

func resetTimeInMonth(year int, month time.Month, resetDay int, loc *time.Location) time.Time {
	if resetDay < 1 {
		resetDay = 1
	}
	if resetDay > 31 {
		resetDay = 31
	}
	daysInMonth := time.Date(year, month+1, 0, 0, 0, 0, 0, loc).Day()
	day := resetDay
	if day > daysInMonth {
		day = daysInMonth
	}
	return time.Date(year, month, day, 0, 0, 0, 0, loc)
}

func calcVPSCycleBounds(now time.Time, resetDay int, loc *time.Location) (time.Time, time.Time) {
	if loc == nil {
		loc = time.UTC
	}
	nowTZ := now.In(loc)
	currReset := resetTimeInMonth(nowTZ.Year(), nowTZ.Month(), resetDay, loc)
	if !nowTZ.Before(currReset) {
		nextMonth := time.Date(nowTZ.Year(), nowTZ.Month()+1, 1, 0, 0, 0, 0, loc)
		return currReset, resetTimeInMonth(nextMonth.Year(), nextMonth.Month(), resetDay, loc)
	}
	prevMonth := time.Date(nowTZ.Year(), nowTZ.Month()-1, 1, 0, 0, 0, 0, loc)
	return resetTimeInMonth(prevMonth.Year(), prevMonth.Month(), resetDay, loc), currReset
}

func (s *Store) GetVPSQuotaConfig() (VPSQuotaConfig, error) {
	cfg := defaultVPSQuotaConfig()
	rows, err := s.db.Query(`SELECT key, value FROM monitor_settings WHERE key IN (?, ?, ?, ?, ?)`,
		settingVPSQuotaEnabled, settingVPSQuotaTotalB, settingVPSResetDay, settingVPSResetTZ, settingVPSTrafficDir)
	if err != nil {
		return cfg, err
	}
	defer rows.Close()

	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) != nil {
			continue
		}
		switch k {
		case settingVPSQuotaEnabled:
			cfg.Enabled = strings.EqualFold(v, "true") || v == "1"
		case settingVPSQuotaTotalB:
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n >= 0 {
				cfg.TotalBytes = n
			}
		case settingVPSResetDay:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 1 && n <= 31 {
				cfg.ResetDay = n
			}
		case settingVPSResetTZ:
			if strings.TrimSpace(v) != "" {
				cfg.ResetTZ = strings.TrimSpace(v)
			}
		case settingVPSTrafficDir:
			cfg.TrafficDirection = normalizeVPSTrafficDirection(v)
		}
	}
	return cfg, rows.Err()
}

func (s *Store) SetVPSQuotaConfig(enabled *bool, totalBytes *int64, resetDay *int, resetTZ *string, trafficDir *string) error {
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	upsert := func(k, v string) error {
		_, err := tx.Exec(`INSERT INTO monitor_settings (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, k, v, now)
		return err
	}

	if enabled != nil {
		val := "false"
		if *enabled {
			val = "true"
		}
		if err := upsert(settingVPSQuotaEnabled, val); err != nil {
			return err
		}
	}
	if totalBytes != nil {
		if *totalBytes < 0 {
			return fmt.Errorf("totalBytes must be >= 0")
		}
		if err := upsert(settingVPSQuotaTotalB, strconv.FormatInt(*totalBytes, 10)); err != nil {
			return err
		}
	}
	if resetDay != nil {
		if *resetDay < 1 || *resetDay > 31 {
			return fmt.Errorf("resetDay must be between 1 and 31")
		}
		if err := upsert(settingVPSResetDay, strconv.Itoa(*resetDay)); err != nil {
			return err
		}
	}
	if resetTZ != nil {
		_, canonical, err := parseResetTimezone(*resetTZ, s.loc)
		if err != nil {
			return err
		}
		if err := upsert(settingVPSResetTZ, canonical); err != nil {
			return err
		}
	}
	if trafficDir != nil {
		if err := upsert(settingVPSTrafficDir, normalizeVPSTrafficDirection(*trafficDir)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) GetVPSCycleStatus(now time.Time) (*VPSCycleStatus, error) {
	cfg, err := s.GetVPSQuotaConfig()
	if err != nil {
		return nil, err
	}
	tzLoc, canonicalTZ, err := parseResetTimezone(cfg.ResetTZ, s.loc)
	if err != nil {
		tzLoc = time.UTC
		canonicalTZ = "UTC"
	}
	cfg.ResetTZ = canonicalTZ

	cycleStart, cycleEnd := calcVPSCycleBounds(now, cfg.ResetDay, tzLoc)
	startLocal := cycleStart.In(s.loc)
	endLocal := cycleEnd.In(s.loc)
	nowLocal := now.In(s.loc)

	startDateStr := startLocal.Format("2006-01-02")
	nowDateStr := nowLocal.Format("2006-01-02")
	// For UI date-range shortcut, end date is inclusive of the cycle end day (or today if inside cycle).
	endDateStr := endLocal.Add(-time.Second).Format("2006-01-02")

	startDayMidnight := time.Date(startLocal.Year(), startLocal.Month(), startLocal.Day(), 0, 0, 0, 0, s.loc)
	nextDayMidnight := startDayMidnight.AddDate(0, 0, 1)

	var usedUp, usedDown, billedUp, billedDown int64
	precisionMode := "exact"

	if cycleStart.Equal(startDayMidnight) {
		_ = s.db.QueryRow(`SELECT
			COALESCE(SUM(up), 0),
			COALESCE(SUM(down), 0),
			COALESCE(SUM(MAX(billed_up, up)), 0),
			COALESCE(SUM(MAX(billed_down, down)), 0)
			FROM daily_traffic WHERE date >= ? AND date <= ?`, startDateStr, nowDateStr).
			Scan(&usedUp, &usedDown, &billedUp, &billedDown)
	} else {
		// Boundary day: try exact speed_buckets from cycleStart until local midnight.
		var bucketCount int64
		var bUp, bDown int64
		_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(up_bytes), 0), COALESCE(SUM(down_bytes), 0)
			FROM speed_buckets WHERE bucket_ts >= ? AND bucket_ts < ? AND bucket_ts <= ?`,
			cycleStart.Unix(), nextDayMidnight.Unix(), now.Unix()).
			Scan(&bucketCount, &bUp, &bDown)

		var dayUp, dayDown, dayBUp, dayBDown int64
		_ = s.db.QueryRow(`SELECT
			COALESCE(SUM(up), 0),
			COALESCE(SUM(down), 0),
			COALESCE(SUM(MAX(billed_up, up)), 0),
			COALESCE(SUM(MAX(billed_down, down)), 0)
			FROM daily_traffic WHERE date = ?`, startDateStr).
			Scan(&dayUp, &dayDown, &dayBUp, &dayBDown)

		if bucketCount > 0 || (dayUp == 0 && dayDown == 0) {
			usedUp += bUp
			usedDown += bDown
			if dayUp > 0 {
				ratio := float64(bUp) / float64(dayUp)
				if ratio > 1 {
					ratio = 1
				}
				billedUp += int64(math.Round(float64(dayBUp) * ratio))
			}
			if dayDown > 0 {
				ratio := float64(bDown) / float64(dayDown)
				if ratio > 1 {
					ratio = 1
				}
				billedDown += int64(math.Round(float64(dayBDown) * ratio))
			}
		} else {
			// speed_buckets for boundary day already pruned; fall back to full boundary day from daily_traffic.
			precisionMode = "daily"
			usedUp += dayUp
			usedDown += dayDown
			billedUp += dayBUp
			billedDown += dayBDown
		}

		if nowDateStr > startDateStr {
			var restUp, restDown, restBUp, restBDown int64
			_ = s.db.QueryRow(`SELECT
				COALESCE(SUM(up), 0),
				COALESCE(SUM(down), 0),
				COALESCE(SUM(MAX(billed_up, up)), 0),
				COALESCE(SUM(MAX(billed_down, down)), 0)
				FROM daily_traffic WHERE date > ? AND date <= ?`, startDateStr, nowDateStr).
				Scan(&restUp, &restDown, &restBUp, &restBDown)
			usedUp += restUp
			usedDown += restDown
			billedUp += restBUp
			billedDown += restBDown
		}
	}

	usedBytes := applyTrafficDirection(usedUp, usedDown, cfg.TrafficDirection)
	billedBytes := applyTrafficDirection(billedUp, billedDown, cfg.TrafficDirection)

	remaining := cfg.TotalBytes - usedBytes
	if remaining < 0 {
		remaining = 0
	}

	totalCycleDays := cycleEnd.Sub(cycleStart).Hours() / 24.0
	if totalCycleDays < 1 {
		totalCycleDays = 30
	}
	elapsedDays := now.Sub(cycleStart).Hours() / 24.0
	if elapsedDays < 0 {
		elapsedDays = 0
	}
	remainingDays := cycleEnd.Sub(now).Hours() / 24.0
	if remainingDays < 0 {
		remainingDays = 0
	}

	// Avoid wild spikes in the first few minutes after reset by using a minimum denominator of 1 hour (1/24 day) when elapsed < 1 day.
	avgDenom := elapsedDays
	if avgDenom < 1.0/24.0 {
		avgDenom = 1.0 / 24.0
	}
	dailyAvg := float64(usedBytes) / avgDenom

	// Recent 7-day average (up to 7 calendar days ending today) for smoother forecast right after a reset.
	sevenDaysAgo := nowLocal.AddDate(0, 0, -6).Format("2006-01-02")
	var r7Up, r7Down int64
	var r7Days int64
	_ = s.db.QueryRow(`SELECT COUNT(DISTINCT date), COALESCE(SUM(up), 0), COALESCE(SUM(down), 0)
		FROM daily_traffic WHERE date >= ? AND date <= ?`, sevenDaysAgo, nowDateStr).
		Scan(&r7Days, &r7Up, &r7Down)
	recent7dAvg := 0.0
	if r7Days > 0 {
		r7Bytes := applyTrafficDirection(r7Up, r7Down, cfg.TrafficDirection)
		denom7 := float64(r7Days)
		if denom7 < 1 {
			denom7 = 1
		}
		recent7dAvg = float64(r7Bytes) / denom7
	}

	estDaysLeft := -1.0
	if cfg.TotalBytes > 0 && dailyAvg > 0 {
		estDaysLeft = float64(remaining) / dailyAvg
	}
	estDaysLeft7d := -1.0
	if cfg.TotalBytes > 0 && recent7dAvg > 0 {
		estDaysLeft7d = float64(remaining) / recent7dAvg
	}

	// Pick the primary forecast rate: if elapsed >= 1 day use cycle avg, else prefer 7d avg if available.
	forecastAvg := dailyAvg
	if elapsedDays < 1.0 && recent7dAvg > 0 {
		forecastAvg = recent7dAvg
	}
	projectedRemain := remaining
	canLastCycle := true
	if cfg.TotalBytes > 0 {
		projectedAdditional := int64(math.Round(forecastAvg * remainingDays))
		projectedRemain = cfg.TotalBytes - usedBytes - projectedAdditional
		canLastCycle = projectedRemain >= 0
	}

	var recommendedDaily int64
	if remaining > 0 && remainingDays > 0 {
		recommendedDaily = int64(math.Floor(float64(remaining) / remainingDays))
	}

	return &VPSCycleStatus{
		Config:           cfg,
		CycleStart:       cycleStart.Unix(),
		CycleEnd:         cycleEnd.Unix(),
		CycleStartDate:   startDateStr,
		CycleEndDate:     endDateStr,
		UsedUp:           usedUp,
		UsedDown:         usedDown,
		UsedBytes:        usedBytes,
		BilledUp:         billedUp,
		BilledDown:       billedDown,
		BilledBytes:      billedBytes,
		RemainingBytes:   remaining,
		ElapsedDays:      math.Round(elapsedDays*100) / 100,
		RemainingDays:    math.Round(remainingDays*100) / 100,
		TotalCycleDays:   math.Round(totalCycleDays*100) / 100,
		DailyAvgBytes:    dailyAvg,
		Recent7dAvgBytes: recent7dAvg,
		EstDaysLeft:      estDaysLeft,
		EstDaysLeft7d:    estDaysLeft7d,
		CanLastCycle:     canLastCycle,
		ProjectedRemain:  projectedRemain,
		RecommendedDaily: recommendedDaily,
		PrecisionMode:    precisionMode,
	}, nil
}
