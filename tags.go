package main

import (
	"net"
	"strings"
)

var telegramCIDRs []*net.IPNet

func init() {
	for _, cidr := range []string{
		"149.154.160.0/20",
		"91.108.4.0/22",
		"91.108.8.0/22",
		"91.108.12.0/22",
		"91.108.16.0/22",
		"91.108.20.0/22",
		"91.108.56.0/22",
		"91.105.192.0/23",
		"185.76.151.0/24",
		"2001:b28:f23d::/48",
		"2001:b28:f23f::/48",
		"2001:67c:4e8::/48",
	} {
		if _, ipNet, err := net.ParseCIDR(cidr); err == nil {
			telegramCIDRs = append(telegramCIDRs, ipNet)
		}
	}
}

// normalizeClientIP strips surrounding IPv6 brackets and whitespace, returning canonical IP text when valid.
func normalizeClientIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimSpace(strings.Trim(s, "[]"))
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	return s
}

func splitHostPortLoose(target string) (host string, port string) {
	s := strings.TrimSpace(target)
	if s == "" {
		return "", ""
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		return strings.ToLower(strings.Trim(h, "[]")), p
	}
	// Bare IPv6 without port (with or without brackets).
	trimmed := strings.Trim(s, "[]")
	if net.ParseIP(trimmed) != nil {
		return strings.ToLower(trimmed), ""
	}
	if idx := strings.LastIndex(s, ":"); idx > 0 && idx < len(s)-1 {
		maybePort := s[idx+1:]
		isDigits := true
		for i := 0; i < len(maybePort); i++ {
			if maybePort[i] < '0' || maybePort[i] > '9' {
				isDigits = false
				break
			}
		}
		if isDigits {
			return strings.ToLower(strings.Trim(s[:idx], "[]")), maybePort
		}
	}
	return strings.ToLower(trimmed), ""
}

func matchDomainSuffix(host string, suffixes []string) bool {
	for _, suf := range suffixes {
		if host == suf || strings.HasSuffix(host, "."+suf) {
			return true
		}
	}
	return false
}

var (
	aiSuffixes = []string{
		"openai.com", "chatgpt.com", "oaistatic.com", "oaiusercontent.com",
		"anthropic.com", "claude.ai", "claudeusercontent.com",
		"gemini.google.com", "generativelanguage.googleapis.com", "aistudio.google.com",
		"makersuite.google.com", "bard.google.com", "notebooklm.google.com",
		"perplexity.ai", "x.ai", "grok.com",
		"cursor.sh", "cursor.com", "cursorapi.com",
		"deepseek.com", "copilot.microsoft.com", "githubcopilot.com",
		"poe.com", "huggingface.co", "midjourney.com", "cohere.ai", "mistral.ai",
	}
	googleSuffixes = []string{
		"google.com", "googleapis.com", "gstatic.com", "googleusercontent.com",
		"googlevideo.com", "youtube.com", "youtu.be", "ytimg.com", "ggpht.com",
		"gvt1.com", "gvt2.com", "gvt3.com", "android.com", "withgoogle.com",
		"1e100.net", "googlezip.net", "appspot.com", "firebaseio.com", "gcp.gvt2.com",
		"google-analytics.com", "googletagmanager.com", "doubleclick.net",
	}
	appleSuffixes = []string{
		"apple.com", "icloud.com", "icloud-content.com", "mzstatic.com",
		"itunes.com", "cdn-apple.com", "aaplimg.com", "apple-dns.net",
		"apple.news", "me.com", "mac.com", "apple-cloudkit.com", "safebrowsing.apple",
	}
	telegramSuffixes = []string{
		"telegram.org", "t.me", "tdesktop.com", "telegra.ph",
		"telesco.pe", "telegram.me", "tg.dev", "contest.com",
	}
	metaSocialSuffixes = []string{
		"whatsapp.net", "whatsapp.com", "facebook.com", "fbcdn.net", "fbsbx.com",
		"instagram.com", "cdninstagram.com", "threads.net",
		"discord.com", "discordapp.com", "discordapp.net", "discord.gg",
		"twitter.com", "x.com", "twimg.com",
		"tiktok.com", "tiktokv.com", "tiktokcdn.com", "byteoversea.com",
	}
	dnsSuffixes = []string{
		"dns.google", "dns.quad9.net", "cloudflare-dns.com", "one.one.one.one",
		"doh.pub", "dns.alidns.com", "doh.opendns.com",
	}
)

// ClassifyDomainTags returns stable category tags for a target domain/IP, outbound, and protocol.
func ClassifyDomainTags(domain, outbound, proto string) []string {
	host, port := splitHostPortLoose(domain)
	if host == "" {
		return nil
	}
	parsedIP := net.ParseIP(host)
	isIP := parsedIP != nil
	proto = strings.ToLower(strings.TrimSpace(proto))
	outbound = strings.ToLower(strings.TrimSpace(outbound))

	var tags []string
	add := func(t string) {
		for _, existing := range tags {
			if existing == t {
				return
			}
		}
		tags = append(tags, t)
	}

	if outbound == "blocked" {
		add("blocked")
	}

	if !isIP {
		if matchDomainSuffix(host, aiSuffixes) {
			add("ai")
		}
		if matchDomainSuffix(host, googleSuffixes) {
			add("google")
		}
		if matchDomainSuffix(host, appleSuffixes) {
			add("apple")
		}
		if matchDomainSuffix(host, telegramSuffixes) {
			add("telegram")
		}
		if matchDomainSuffix(host, metaSocialSuffixes) {
			add("social")
		}
		if matchDomainSuffix(host, dnsSuffixes) {
			add("dns")
		}
	} else {
		add("ip")
		for _, ipNet := range telegramCIDRs {
			if ipNet.Contains(parsedIP) {
				add("telegram")
				break
			}
		}
		switch host {
		case "1.1.1.1", "1.0.0.1", "8.8.8.8", "8.8.4.4", "9.9.9.9", "149.112.112.112", "208.67.222.222", "208.67.220.220":
			if port == "" || port == "53" || port == "853" || port == "443" {
				add("dns")
			}
		}
	}

	if port == "53" || port == "853" {
		add("dns")
	}

	// UDP hole punching / STUN / TURN / WebRTC / P2P detection.
	isStunPort := port == "3478" || port == "5349" || (port >= "19302" && port <= "19309" && len(port) == 5)
	isStunHost := !isIP && (strings.HasPrefix(host, "stun.") || strings.HasPrefix(host, "turn.") ||
		strings.Contains(host, ".stun.") || strings.Contains(host, ".turn.") ||
		strings.HasPrefix(host, "ice.") || strings.Contains(host, "stunserver"))
	isGenericUDP := proto == "udp" && port != "53" && port != "853" && port != "443" && port != "80" && port != "123"
	if isStunPort || isStunHost || isGenericUDP {
		add("udp-punch")
	}

	return tags
}

func hasTag(tags []string, want string) bool {
	want = strings.ToLower(strings.TrimSpace(want))
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
}
