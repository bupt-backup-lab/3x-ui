package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var embeddedIndexHTML []byte

//go:embed web/sub-widget.js
var embeddedSubWidgetJS []byte

const authCookieName = "xui_monitor_auth"

type subRateLimiter struct {
	mu          sync.Mutex
	lastKeyReq  map[string]time.Time
	ipWindowReq map[string][]time.Time
}

func newSubRateLimiter() *subRateLimiter {
	return &subRateLimiter{
		lastKeyReq:  make(map[string]time.Time),
		ipWindowReq: make(map[string][]time.Time),
	}
}

func (l *subRateLimiter) allow(ip, subID string, cooldown time.Duration, now time.Time) (bool, int) {
	if l == nil || cooldown <= 0 {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.lastKeyReq) > 2048 {
		cutoff := now.Add(-cooldown * 2)
		for k, ts := range l.lastKeyReq {
			if ts.Before(cutoff) {
				delete(l.lastKeyReq, k)
			}
		}
		if len(l.lastKeyReq) > 4096 {
			l.lastKeyReq = make(map[string]time.Time)
		}
	}
	if len(l.ipWindowReq) > 2048 {
		cutoff := now.Add(-cooldown * 2)
		for k, list := range l.ipWindowReq {
			if len(list) == 0 || list[len(list)-1].Before(cutoff) {
				delete(l.ipWindowReq, k)
			}
		}
		if len(l.ipWindowReq) > 4096 {
			l.ipWindowReq = make(map[string][]time.Time)
		}
	}

	// Guard against subId enumeration from one IP.
	cutoff := now.Add(-cooldown)
	recent := l.ipWindowReq[ip][:0]
	for _, ts := range l.ipWindowReq[ip] {
		if ts.After(cutoff) {
			recent = append(recent, ts)
		}
	}
	if len(recent) >= 12 {
		retryAfter := int(math.Ceil((cooldown - now.Sub(recent[0])).Seconds()))
		if retryAfter < 1 {
			retryAfter = 1
		}
		l.ipWindowReq[ip] = recent
		return false, retryAfter
	}

	key := ip + "|" + subID
	if prev, ok := l.lastKeyReq[key]; ok {
		elapsed := now.Sub(prev)
		if elapsed < cooldown {
			retryAfter := int(math.Ceil((cooldown - elapsed).Seconds()))
			if retryAfter < 1 {
				retryAfter = 1
			}
			l.ipWindowReq[ip] = recent
			return false, retryAfter
		}
	}

	l.lastKeyReq[key] = now
	l.ipWindowReq[ip] = append(recent, now)
	return true, 0
}

func extractRequestIP(r *http.Request) string {
	if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" {
		return realIP
	}
	if fwd := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); fwd != "" {
		first, _, _ := strings.Cut(fwd, ",")
		if first = strings.TrimSpace(first); first != "" {
			return first
		}
	}
	if host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr)); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

// Server serves the embedded single-page Web UI and monitoring/quota APIs.
type Server struct {
	cfg               *Config
	store             *Store
	reconcileFn       func(context.Context) (*ReconcileResult, error)
	multiplierFlushFn func(context.Context, bool) (*MultiplierFlushResult, error)
	subLimiter        *subRateLimiter
}

func NewServer(cfg *Config, store *Store, reconcileFn ...func(context.Context) (*ReconcileResult, error)) *Server {
	var fn func(context.Context) (*ReconcileResult, error)
	if len(reconcileFn) > 0 {
		fn = reconcileFn[0]
	}
	return &Server{cfg: cfg, store: store, reconcileFn: fn, subLimiter: newSubRateLimiter()}
}

func (s *Server) WithMultiplierFlush(fn func(context.Context, bool) (*MultiplierFlushResult, error)) *Server {
	s.multiplierFlushFn = fn
	return s
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/sub-widget.js", s.handleSubWidgetJS)
	mux.HandleFunc("/api/public/sub-info", s.handlePublicSubInfo)
	mux.HandleFunc("/api/login", s.handleLogin)
	mux.HandleFunc("/api/logout", s.handleLogout)
	mux.HandleFunc("/api/auth/check", s.handleAuthCheck)
	mux.HandleFunc("/api/overview", s.requireAuth(s.handleOverview))
	mux.HandleFunc("/api/clients/batch-summary", s.requireAuth(s.handleBatchSummary))
	mux.HandleFunc("/api/client", s.requireAuth(s.handleClientDetail))
	mux.HandleFunc("/api/client/speed", s.requireAuth(s.handleClientSpeed))
	mux.HandleFunc("/api/client/domains", s.requireAuth(s.handleClientDomains))
	mux.HandleFunc("/api/client/domain/stats", s.requireAuth(s.handleClientDomainStats))
	mux.HandleFunc("/api/vps-quota", s.requireAuth(s.handleVPSQuota))
	mux.HandleFunc("/api/search", s.requireAuth(s.handleGlobalSearch))
	mux.HandleFunc("/api/quota/config", s.requireAuth(s.handleQuotaConfig))
	mux.HandleFunc("/api/quota/settings", s.requireAuth(s.handleQuotaSettings))
	mux.HandleFunc("/api/quota/rule", s.requireAuth(s.handleQuotaRuleUpsert))
	mux.HandleFunc("/api/quota/rule/delete", s.requireAuth(s.handleQuotaRuleDelete))
	mux.HandleFunc("/api/quota/reconcile", s.requireAuth(s.handleQuotaReconcile))
	mux.HandleFunc("/api/multiplier/config", s.requireAuth(s.handleMultiplierConfig))
	mux.HandleFunc("/api/multiplier/settings", s.requireAuth(s.handleMultiplierSettings))
	mux.HandleFunc("/api/multiplier/rule", s.requireAuth(s.handleMultiplierRuleUpsert))
	mux.HandleFunc("/api/multiplier/rule/delete", s.requireAuth(s.handleMultiplierRuleDelete))
	mux.HandleFunc("/api/multiplier/flush", s.requireAuth(s.handleMultiplierFlush))
	mux.HandleFunc("/api/multiplier/clear-pending", s.requireAuth(s.handleMultiplierClearPending))
	mux.HandleFunc("/api/notices", s.requireAuth(s.handleNoticesList))
	mux.HandleFunc("/api/notices/upsert", s.requireAuth(s.handleNoticeUpsert))
	mux.HandleFunc("/api/notices/reorder", s.requireAuth(s.handleNoticeReorder))
	mux.HandleFunc("/api/notices/delete", s.requireAuth(s.handleNoticeDelete))
	mux.HandleFunc("/", s.handleIndex)

	return s.wrapMiddleware(mux)
}

func (s *Server) wrapMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if origin := r.Header.Get("Origin"); origin != "" && s.isAllowedOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Monitor-Token")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		// Support both stripped and unstripped Nginx subpath reverse proxies.
		if s.cfg.BasePath != "" {
			if r.URL.Path == s.cfg.BasePath {
				target := s.cfg.BasePath + "/"
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
			if after, ok := strings.CutPrefix(r.URL.Path, s.cfg.BasePath+"/"); ok {
				r2 := r.Clone(r.Context())
				r2.URL.Path = "/" + after
				next.ServeHTTP(w, r2)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) isAllowedOrigin(origin string) bool {
	for _, allowed := range s.cfg.CORSOrigins {
		if allowed == "*" || strings.EqualFold(allowed, origin) {
			return true
		}
	}
	return false
}

func (s *Server) sessionCookieValue() string {
	mac := hmac.New(sha256.New, []byte(s.cfg.AuthToken))
	mac.Write([]byte("xui-monitor-session-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) isAuthenticated(r *http.Request) bool {
	if s.cfg.AuthToken == "" {
		return true
	}
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if subtleEqual(bearer, s.cfg.AuthToken) {
			return true
		}
	}
	if hdr := r.Header.Get("X-Monitor-Token"); hdr != "" {
		if subtleEqual(hdr, s.cfg.AuthToken) {
			return true
		}
	}
	if c, err := r.Cookie(authCookieName); err == nil && c.Value != "" {
		if subtleEqual(c.Value, s.sessionCookieValue()) {
			return true
		}
	}
	return false
}

func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isAuthenticated(r) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": Version})
}

func (s *Server) handleSubWidgetJS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(embeddedSubWidgetJS)
}

func (s *Server) handlePublicSubInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	subID := strings.TrimSpace(r.URL.Query().Get("subId"))
	if s.cfg.SubInfoCooldownSeconds > 0 {
		ip := extractRequestIP(r)
		cooldown := time.Duration(s.cfg.SubInfoCooldownSeconds) * time.Second
		if ok, retryAfter := s.subLimiter.allow(ip, subID, cooldown, time.Now()); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error":           "rate_limited",
				"message":         "访问过于频繁，请稍后再试",
				"retryAfter":      retryAfter,
				"cooldownSeconds": s.cfg.SubInfoCooldownSeconds,
			})
			return
		}
	}
	data, err := s.store.GetPublicSubInfo(subID, time.Now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	data.CooldownSeconds = s.cfg.SubInfoCooldownSeconds
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(embeddedIndexHTML)
}

func (s *Server) handleAuthCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	authed := s.isAuthenticated(r)
	status := http.StatusOK
	if !authed {
		status = http.StatusUnauthorized
	}
	writeJSON(w, status, map[string]any{
		"authenticated": authed,
		"authRequired":  s.cfg.AuthToken != "",
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.cfg.AuthToken == "" {
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
		return
	}
	var body struct {
		Password string `json:"password"`
		Token    string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	candidate := body.Password
	if candidate == "" {
		candidate = body.Token
	}
	if !subtleEqual(candidate, s.cfg.AuthToken) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid password"})
		return
	}
	cookiePath := "/"
	if s.cfg.BasePath != "" {
		cookiePath = s.cfg.BasePath + "/"
	}
	isHTTPS := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    s.sessionCookieValue(),
		Path:     cookiePath,
		MaxAge:   30 * 24 * 3600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS,
	})
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cookiePath := "/"
	if s.cfg.BasePath != "" {
		cookiePath = s.cfg.BasePath + "/"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    "",
		Path:     cookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	date := strings.TrimSpace(r.URL.Query().Get("date"))
	days := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			days = n
		}
	}
	data, err := s.store.GetOverview(date, days)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleBatchSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	date := strings.TrimSpace(r.URL.Query().Get("date"))
	data, err := s.store.GetBatchSummary(date)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	activeCount, activeList := s.store.GetActiveIPSnapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"date":                firstNonEmpty(date, time.Now().In(s.cfg.Location).Format("2006-01-02")),
		"activeUniqueIps":     activeCount,
		"activeWindowSeconds": DefaultActiveIPWindowSeconds,
		"activeIpList":        activeList,
		"clients":             data,
	})
}

func (s *Server) handleClientDetail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "email is required"})
		return
	}
	data, err := s.store.GetClientDetail(email, s.cfg.BucketSeconds)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleClientSpeed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "email is required"})
		return
	}
	date := strings.TrimSpace(r.URL.Query().Get("date"))
	displayBucket := s.cfg.BucketSeconds
	if raw := strings.TrimSpace(r.URL.Query().Get("bucket")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= s.cfg.BucketSeconds && n <= 3600 {
			displayBucket = n
		}
	}
	data, err := s.store.GetClientSpeed(email, date, s.cfg.BucketSeconds, displayBucket)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleClientDomains(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "email is required"})
		return
	}
	date := strings.TrimSpace(r.URL.Query().Get("date"))
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	outbound := strings.TrimSpace(r.URL.Query().Get("outbound"))
	tag := strings.TrimSpace(r.URL.Query().Get("tag"))
	hideIP := r.URL.Query().Get("hideIp") == "1" || strings.EqualFold(r.URL.Query().Get("hideIp"), "true")
	limit := 300
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	data, err := s.store.GetClientDomains(email, date, query, outbound, tag, hideIP, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleClientDomainStats(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	domain := strings.TrimSpace(r.URL.Query().Get("domain"))
	if email == "" || domain == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "email and domain are required"})
		return
	}
	data, err := s.store.GetClientDomainStats(email, domain)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleVPSQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		data, err := s.store.GetVPSCycleStatus(time.Now())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, data)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Enabled          *bool   `json:"enabled"`
		TotalBytes       *int64  `json:"totalBytes"`
		ResetDay         *int    `json:"resetDay"`
		ResetTZ          *string `json:"resetTz"`
		TrafficDirection *string `json:"trafficDirection"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if err := s.store.SetVPSQuotaConfig(req.Enabled, req.TotalBytes, req.ResetDay, req.ResetTZ, req.TrafficDirection); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	data, err := s.store.GetVPSCycleStatus(time.Now())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := 60
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	data, err := s.store.SearchGlobal(q, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) triggerReconcile(ctx context.Context) (*ReconcileResult, error) {
	if s.reconcileFn == nil {
		return &ReconcileResult{}, nil
	}
	rCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.reconcileFn(rCtx)
}

func (s *Server) handleQuotaConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	data, err := s.store.GetQuotaConfig(s.cfg.DailyQuotaEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleQuotaSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Enabled                *bool  `json:"enabled"`
		IncludeMultiplier      *bool  `json:"includeMultiplier"`
		ShowDailyOnSub         *bool  `json:"showDailyOnSub"`
		DefaultDailyQuotaBytes *int64 `json:"defaultDailyQuotaBytes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if err := s.store.SetQuotaSettings(req.Enabled, req.DefaultDailyQuotaBytes, req.IncludeMultiplier, req.ShowDailyOnSub); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	reconcileRes, recErr := s.triggerReconcile(r.Context())
	cfgResp, err := s.store.GetQuotaConfig(s.cfg.DailyQuotaEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := map[string]any{"config": cfgResp, "reconcile": reconcileRes}
	if recErr != nil {
		out["reconcileError"] = recErr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleQuotaRuleUpsert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ScopeType  string   `json:"scopeType"`
		ScopeKey   string   `json:"scopeKey"`
		ScopeKeys  []string `json:"scopeKeys"`
		LimitBytes int64    `json:"limitBytes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	keys := req.ScopeKeys
	if req.ScopeKey != "" {
		keys = append([]string{req.ScopeKey}, keys...)
	}
	if len(keys) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "scopeKey is required"})
		return
	}
	for _, k := range keys {
		if err := s.store.UpsertQuotaRule(req.ScopeType, k, req.LimitBytes); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	reconcileRes, recErr := s.triggerReconcile(r.Context())
	cfgResp, err := s.store.GetQuotaConfig(s.cfg.DailyQuotaEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := map[string]any{"config": cfgResp, "reconcile": reconcileRes}
	if recErr != nil {
		out["reconcileError"] = recErr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleQuotaRuleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ScopeType string   `json:"scopeType"`
		ScopeKey  string   `json:"scopeKey"`
		ScopeKeys []string `json:"scopeKeys"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	keys := req.ScopeKeys
	if req.ScopeKey != "" {
		keys = append([]string{req.ScopeKey}, keys...)
	}
	if len(keys) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "scopeKey is required"})
		return
	}
	for _, k := range keys {
		if err := s.store.DeleteQuotaRule(req.ScopeType, k); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	reconcileRes, recErr := s.triggerReconcile(r.Context())
	cfgResp, err := s.store.GetQuotaConfig(s.cfg.DailyQuotaEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	out := map[string]any{"config": cfgResp, "reconcile": reconcileRes}
	if recErr != nil {
		out["reconcileError"] = recErr.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleQuotaReconcile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	res, err := s.triggerReconcile(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleMultiplierConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	data, err := s.store.GetMultiplierConfig(s.cfg.TrafficMultiplierEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, data)
}

func (s *Server) handleMultiplierSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Enabled              *bool    `json:"enabled"`
		DefaultMultiplier    *float64 `json:"defaultMultiplier"`
		DefaultMinCycleBytes *int64   `json:"defaultMinCycleBytes"`
		DefaultMinDailyBytes *int64   `json:"defaultMinDailyBytes"`
		FlushStepBytes       *int64   `json:"flushStepBytes"`
		IdleFlushSeconds     *int64   `json:"idleFlushSeconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if err := s.store.SetMultiplierSettings(req.Enabled, req.DefaultMultiplier, req.DefaultMinCycleBytes, req.DefaultMinDailyBytes, req.FlushStepBytes, req.IdleFlushSeconds); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	cfgResp, err := s.store.GetMultiplierConfig(s.cfg.TrafficMultiplierEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfgResp})
}

func (s *Server) handleMultiplierRuleUpsert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ScopeType     string   `json:"scopeType"`
		ScopeKey      string   `json:"scopeKey"`
		ScopeKeys     []string `json:"scopeKeys"`
		Multiplier    float64  `json:"multiplier"`
		MinCycleBytes int64    `json:"minCycleBytes"`
		MinDailyBytes int64    `json:"minDailyBytes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	keys := req.ScopeKeys
	if req.ScopeKey != "" {
		keys = append([]string{req.ScopeKey}, keys...)
	}
	if len(keys) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "scopeKey is required"})
		return
	}
	for _, k := range keys {
		if err := s.store.UpsertMultiplierRule(req.ScopeType, k, req.Multiplier, req.MinCycleBytes, req.MinDailyBytes); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	cfgResp, err := s.store.GetMultiplierConfig(s.cfg.TrafficMultiplierEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfgResp})
}

func (s *Server) handleMultiplierRuleDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ScopeType string   `json:"scopeType"`
		ScopeKey  string   `json:"scopeKey"`
		ScopeKeys []string `json:"scopeKeys"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	keys := req.ScopeKeys
	if req.ScopeKey != "" {
		keys = append([]string{req.ScopeKey}, keys...)
	}
	if len(keys) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "scopeKey is required"})
		return
	}
	for _, k := range keys {
		if err := s.store.DeleteMultiplierRule(req.ScopeType, k); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}
	cfgResp, err := s.store.GetMultiplierConfig(s.cfg.TrafficMultiplierEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfgResp})
}

func (s *Server) handleMultiplierFlush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var flushRes *MultiplierFlushResult
	if s.multiplierFlushFn != nil {
		rCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		res, err := s.multiplierFlushFn(rCtx, true)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		flushRes = res
	} else {
		flushRes = &MultiplierFlushResult{Flushed: []string{}}
	}
	cfgResp, err := s.store.GetMultiplierConfig(s.cfg.TrafficMultiplierEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"flush": flushRes, "config": cfgResp})
}

func (s *Server) handleMultiplierClearPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if err := s.store.ClearPendingMultiplier(req.Email); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	cfgResp, err := s.store.GetMultiplierConfig(s.cfg.TrafficMultiplierEnabled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"config": cfgResp})
}

func (s *Server) handleNoticesList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	list, err := s.store.ListSubNotices()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": list})
}

func (s *Server) handleNoticeUpsert(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID        int64    `json:"id"`
		ScopeType string   `json:"scopeType"`
		ScopeKey  string   `json:"scopeKey"`
		ScopeKeys []string `json:"scopeKeys"`
		Title     string   `json:"title"`
		Content   string   `json:"content"`
		Enabled   *bool    `json:"enabled"`
		Pinned    *bool    `json:"pinned"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	en := true
	if req.Enabled != nil {
		en = *req.Enabled
	}
	pinned := false
	if req.Pinned != nil {
		pinned = *req.Pinned
	}

	rawKeys := make([]string, 0, len(req.ScopeKeys)+1)
	if strings.TrimSpace(req.ScopeKey) != "" {
		rawKeys = append(rawKeys, req.ScopeKey)
	}
	rawKeys = append(rawKeys, req.ScopeKeys...)
	seen := make(map[string]bool)
	keys := make([]string, 0, len(rawKeys))
	for _, k := range rawKeys {
		trimmed := strings.TrimSpace(k)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			keys = append(keys, trimmed)
		}
	}

	createdCount := 0
	if req.ID > 0 || req.ScopeType == "global" {
		singleKey := ""
		if len(keys) > 0 {
			singleKey = keys[0]
		}
		if err := s.store.UpsertSubNotice(req.ID, req.ScopeType, singleKey, req.Title, req.Content, en, pinned); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		createdCount = 1
	} else {
		if len(keys) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "scopeKey is required"})
			return
		}
		for _, k := range keys {
			if err := s.store.UpsertSubNotice(0, req.ScopeType, k, req.Title, req.Content, en, pinned); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			createdCount++
		}
	}

	list, err := s.store.ListSubNotices()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": list, "createdCount": createdCount})
}

func (s *Server) handleNoticeReorder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if err := s.store.ReorderSubNotices(req.IDs); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	list, err := s.store.ListSubNotices()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": list})
}

func (s *Server) handleNoticeDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID        int64  `json:"id"`
		ScopeType string `json:"scopeType"`
		ScopeKey  string `json:"scopeKey"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	if err := s.store.DeleteSubNotice(req.ID, req.ScopeType, req.ScopeKey); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	list, err := s.store.ListSubNotices()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": list})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
