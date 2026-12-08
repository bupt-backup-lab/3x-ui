package main

import (
	"flag"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime settings for xui-monitor.
type Config struct {
	ShowVersion         bool
	ListenAddr          string
	BasePath            string
	AuthToken           string
	CORSOrigins         []string
	PanelURL            string
	PanelToken          string
	InsecureTLS         bool
	DBPath              string
	LogFile             string
	AccessLogPath       string
	TrafficInterval     time.Duration
	IPInterval          time.Duration
	MetaInterval        time.Duration
	LogInterval         time.Duration
	BucketSeconds       int
	SpeedRetentionDays  int
	DomainRetentionDays int
	DailyQuotaEnabled        bool
	DefaultDailyQuotaB       int64 // -1 if env not specified
	TrafficMultiplierEnabled bool
	SubInfoCooldownSeconds   int
	Location                 *time.Location
}

func loadConfig() (*Config, error) {
	defaultDailyB := int64(-1)
	if raw := strings.TrimSpace(os.Getenv("DEFAULT_DAILY_QUOTA_GB")); raw != "" {
		if gb, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(gb) && !math.IsInf(gb, 0) && gb >= 0 {
			defaultDailyB = int64(math.Round(gb * 1024 * 1024 * 1024))
		}
	}

	cfg := &Config{
		ListenAddr:          envOrDefault("MONITOR_LISTEN", "127.0.0.1:8090"),
		BasePath:            normalizeBasePath(os.Getenv("MONITOR_BASE_PATH")),
		AuthToken:           strings.TrimSpace(firstNonEmpty(os.Getenv("MONITOR_PASSWORD"), os.Getenv("MONITOR_TOKEN"))),
		CORSOrigins:         splitCSV(os.Getenv("MONITOR_CORS_ORIGINS")),
		PanelURL:            strings.TrimRight(strings.TrimSpace(os.Getenv("XUI_PANEL_URL")), "/"),
		PanelToken:          strings.TrimSpace(os.Getenv("XUI_API_TOKEN")),
		InsecureTLS:         envBool("XUI_INSECURE_TLS", false),
		DBPath:              envOrDefault("MONITOR_DB_PATH", "./monitor.db"),
		LogFile:             strings.TrimSpace(os.Getenv("MONITOR_LOG_FILE")),
		AccessLogPath:       strings.TrimSpace(os.Getenv("XRAY_ACCESS_LOG")),
		TrafficInterval:     envDuration("TRAFFIC_INTERVAL", 5*time.Second),
		IPInterval:          envDuration("IP_INTERVAL", 60*time.Second),
		MetaInterval:        envDuration("META_INTERVAL", 60*time.Second),
		LogInterval:         envDuration("LOG_INTERVAL", 3*time.Second),
		BucketSeconds:       envInt("SPEED_BUCKET_SECONDS", 60),
		SpeedRetentionDays:  envInt("SPEED_RETENTION_DAYS", 0),
		DomainRetentionDays: envInt("DOMAIN_RETENTION_DAYS", 0),
		DailyQuotaEnabled:        envBool("DAILY_QUOTA_ENABLED", true),
		DefaultDailyQuotaB:       defaultDailyB,
		TrafficMultiplierEnabled: envBool("TRAFFIC_MULTIPLIER_ENABLED", true),
		SubInfoCooldownSeconds:   envInt("SUB_INFO_COOLDOWN_SECONDS", 10),
	}

	flag.BoolVar(&cfg.ShowVersion, "version", false, "Print version and exit")
	flag.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	baseFlag := flag.String("base-path", cfg.BasePath, "URL base path for reverse proxy subpath")
	flag.StringVar(&cfg.AuthToken, "password", cfg.AuthToken, "Access password / Bearer token")
	flag.StringVar(&cfg.PanelURL, "panel-url", cfg.PanelURL, "3x-ui panel URL including base path")
	flag.StringVar(&cfg.PanelToken, "panel-token", cfg.PanelToken, "3x-ui admin API token")
	flag.BoolVar(&cfg.InsecureTLS, "insecure-tls", cfg.InsecureTLS, "Skip TLS verification for panel URL")
	flag.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database file path")
	flag.StringVar(&cfg.LogFile, "log-file", cfg.LogFile, "Optional service log file path (appended, never truncated)")
	flag.StringVar(&cfg.AccessLogPath, "access-log", cfg.AccessLogPath, "Xray access.log file path")
	flag.DurationVar(&cfg.TrafficInterval, "traffic-interval", cfg.TrafficInterval, "Traffic snapshot poll interval")
	flag.DurationVar(&cfg.IPInterval, "ip-interval", cfg.IPInterval, "Client IP poll interval")
	flag.DurationVar(&cfg.MetaInterval, "meta-interval", cfg.MetaInterval, "Client metadata poll interval")
	flag.DurationVar(&cfg.LogInterval, "log-interval", cfg.LogInterval, "Access log tail interval")
	flag.IntVar(&cfg.BucketSeconds, "bucket-seconds", cfg.BucketSeconds, "Speed bucket duration in seconds")
	flag.IntVar(&cfg.SpeedRetentionDays, "speed-retention-days", cfg.SpeedRetentionDays, "Days to retain speed buckets (0 keeps forever)")
	flag.IntVar(&cfg.DomainRetentionDays, "domain-retention-days", cfg.DomainRetentionDays, "Days to retain domain history (0 keeps forever)")
	flag.BoolVar(&cfg.DailyQuotaEnabled, "daily-quota", cfg.DailyQuotaEnabled, "Enable daily quota auto-disable and midnight re-enable")
	flag.BoolVar(&cfg.TrafficMultiplierEnabled, "traffic-multiplier", cfg.TrafficMultiplierEnabled, "Enable dynamic traffic multiplier writeback")
	flag.IntVar(&cfg.SubInfoCooldownSeconds, "sub-info-cooldown-seconds", cfg.SubInfoCooldownSeconds, "Public sub-info endpoint per-visitor cooldown in seconds (0 disables)")
	flag.Parse()

	if cfg.ShowVersion {
		return cfg, nil
	}

	cfg.BasePath = normalizeBasePath(*baseFlag)
	cfg.PanelURL = strings.TrimRight(strings.TrimSpace(cfg.PanelURL), "/")

	tzName := strings.TrimSpace(os.Getenv("TZ"))
	if tzName == "" {
		cfg.Location = time.Local
	} else {
		loc, err := time.LoadLocation(tzName)
		if err != nil {
			return nil, fmt.Errorf("invalid TZ %q: %w", tzName, err)
		}
		cfg.Location = loc
	}

	if cfg.PanelURL == "" {
		return nil, fmt.Errorf("XUI_PANEL_URL (or -panel-url) is required")
	}
	if cfg.PanelToken == "" {
		return nil, fmt.Errorf("XUI_API_TOKEN (or -panel-token) is required")
	}
	if cfg.BucketSeconds < 5 {
		cfg.BucketSeconds = 5
	}
	if cfg.TrafficInterval < 5*time.Second {
		cfg.TrafficInterval = 5 * time.Second
	}
	if cfg.IPInterval < 10*time.Second {
		cfg.IPInterval = 10 * time.Second
	}
	if cfg.MetaInterval < 15*time.Second {
		cfg.MetaInterval = 15 * time.Second
	}
	if cfg.LogInterval < time.Second {
		cfg.LogInterval = time.Second
	}
	return cfg, nil
}

func normalizeBasePath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envDuration(key string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}
