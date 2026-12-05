package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// XUIClient calls the 3x-ui panel REST API with an admin Bearer token.
type XUIClient struct {
	baseURL string
	token   string
	http    *http.Client
}

type apiEnvelope struct {
	Success bool            `json:"success"`
	Msg     string          `json:"msg"`
	Obj     json.RawMessage `json:"obj"`
}

// TrafficSnapshot mirrors the subset of NodeTrafficSnapshotV1 needed for monitoring.
type TrafficSnapshot struct {
	Clients       []ClientTrafficRow  `json:"clients"`
	OnlineEmails  []string            `json:"onlineEmails"`
	OnlineTree    map[string][]string `json:"onlineTree"`
	LastOnlineMap map[string]int64    `json:"lastOnlineMap"`
}

type ClientTrafficRow struct {
	ID         int    `json:"id"`
	InboundID  int    `json:"inboundId"`
	Email      string `json:"email"`
	Enable     bool   `json:"enable"`
	Up         int64  `json:"up"`
	Down       int64  `json:"down"`
	Total      int64  `json:"total"`
	ExpiryTime int64  `json:"expiryTime"`
	ResetCount int    `json:"resetCount"`
	LastOnline int64  `json:"lastOnline"`
}

// ClientMetaRow mirrors group/comment metadata from /panel/api/clients/list.
type ClientMetaRow struct {
	Email      string `json:"email"`
	Group      string `json:"group"`
	Comment    string `json:"comment"`
	TotalGB    int64  `json:"totalGB"`
	ExpiryTime int64  `json:"expiryTime"`
	Enable     bool   `json:"enable"`
}

// ServerStatus mirrors the lightweight subset of /panel/api/server/status.
type ServerStatus struct {
	CPU    float64 `json:"cpu"`
	Uptime uint64  `json:"uptime"`
	Mem    struct {
		Current uint64 `json:"current"`
		Total   uint64 `json:"total"`
	} `json:"mem"`
	Xray struct {
		State   string `json:"state"`
		Version string `json:"version"`
	} `json:"xray"`
	NetIO struct {
		Up   uint64 `json:"up"`
		Down uint64 `json:"down"`
	} `json:"netIO"`
}

// ClientIPEntry mirrors model.ClientIpEntry.
type ClientIPEntry struct {
	IP        string `json:"ip"`
	Timestamp int64  `json:"timestamp"`
}

type rawInboundClientIPs struct {
	ClientEmail string          `json:"clientEmail"`
	Ips         json.RawMessage `json:"ips"`
}

// UsageHistory mirrors the lifetime fields of service.ClientUsageHistory.
type UsageHistory struct {
	Email        string `json:"email"`
	LifetimeUp   int64  `json:"lifetimeUp"`
	LifetimeDown int64  `json:"lifetimeDown"`
	CurrentUp    int64  `json:"currentUp"`
	CurrentDown  int64  `json:"currentDown"`
}

func NewXUIClient(baseURL, token string, insecureTLS bool) *XUIClient {
	tr := &http.Transport{
		MaxIdleConns:        4,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	if insecureTLS {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &XUIClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http: &http.Client{
			Timeout:   15 * time.Second,
			Transport: tr,
		},
	}
}

func (c *XUIClient) getJSON(ctx context.Context, path string, out any) error {
	return c.doJSON(ctx, http.MethodGet, path, out)
}

func (c *XUIClient) postJSON(ctx context.Context, path string, out any) error {
	return c.doJSON(ctx, http.MethodPost, path, out)
}

func (c *XUIClient) doJSON(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("panel %s returned HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var env apiEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("decode %s envelope: %w", path, err)
	}
	if !env.Success {
		return fmt.Errorf("panel %s unsuccessful: %s", path, env.Msg)
	}
	if out == nil || len(env.Obj) == 0 || string(env.Obj) == "null" {
		return nil
	}
	if err := json.Unmarshal(env.Obj, out); err != nil {
		return fmt.Errorf("decode %s obj: %w", path, err)
	}
	return nil
}

// FetchOnlineClients calls POST /panel/api/clients/onlines (the same endpoint the 3x-ui UI uses).
func (c *XUIClient) FetchOnlineClients(ctx context.Context) ([]string, error) {
	var emails []string
	err := c.postJSON(ctx, "/panel/api/clients/onlines", &emails)
	if err == nil {
		return emails, nil
	}
	var fallback []string
	if err2 := c.postJSON(ctx, "/panel/api/inbounds/onlines", &fallback); err2 == nil {
		return fallback, nil
	}
	return nil, err
}

func (c *XUIClient) FetchTrafficSnapshot(ctx context.Context) (*TrafficSnapshot, error) {
	var snap TrafficSnapshot
	if err := c.getJSON(ctx, "/panel/api/inbounds/trafficSnapshot", &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (c *XUIClient) FetchClientMetadata(ctx context.Context) ([]ClientMetaRow, error) {
	var list []ClientMetaRow
	if err := c.getJSON(ctx, "/panel/api/clients/list", &list); err != nil {
		return nil, err
	}
	return list, nil
}

func (c *XUIClient) FetchServerStatus(ctx context.Context) (*ServerStatus, error) {
	var st ServerStatus
	if err := c.getJSON(ctx, "/panel/api/server/status", &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (c *XUIClient) FetchUsageHistory(ctx context.Context, email string) (*UsageHistory, error) {
	var h UsageHistory
	path := "/panel/api/clients/usageHistory/" + url.PathEscape(email)
	if err := c.getJSON(ctx, path, &h); err != nil {
		return nil, err
	}
	return &h, nil
}

func (c *XUIClient) FetchClientIPs(ctx context.Context) (map[string][]ClientIPEntry, error) {
	var rows []rawInboundClientIPs
	if err := c.getJSON(ctx, "/panel/api/server/clientIps", &rows); err != nil {
		return nil, err
	}
	out := make(map[string][]ClientIPEntry, len(rows))
	for _, row := range rows {
		email := strings.TrimSpace(row.ClientEmail)
		if email == "" {
			continue
		}
		entries := decodeClientIPEntries(row.Ips)
		if len(entries) > 0 {
			out[email] = entries
		}
	}
	return out, nil
}

func decodeClientIPEntries(raw json.RawMessage) []ClientIPEntry {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var inner string
		if err := json.Unmarshal(raw, &inner); err != nil || strings.TrimSpace(inner) == "" {
			return nil
		}
		raw = json.RawMessage(inner)
	}
	var entries []ClientIPEntry
	if err := json.Unmarshal(raw, &entries); err == nil && len(entries) > 0 {
		out := make([]ClientIPEntry, 0, len(entries))
		for _, e := range entries {
			if ip := strings.TrimSpace(e.IP); ip != "" {
				out = append(out, ClientIPEntry{IP: ip, Timestamp: e.Timestamp})
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	var plain []string
	if err := json.Unmarshal(raw, &plain); err == nil && len(plain) > 0 {
		out := make([]ClientIPEntry, 0, len(plain))
		for _, ip := range plain {
			if s := strings.TrimSpace(ip); s != "" {
				out = append(out, ClientIPEntry{IP: s})
			}
		}
		return out
	}
	return nil
}
