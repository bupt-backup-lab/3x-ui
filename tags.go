package main

import (
	"net"
	"strings"
)

var (
	telegramCIDRs []*net.IPNet
	appleCIDRs    []*net.IPNet
)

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
	for _, cidr := range []string{
		"17.0.0.0/8",
	} {
		if _, ipNet, err := net.ParseCIDR(cidr); err == nil {
			appleCIDRs = append(appleCIDRs, ipNet)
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

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isStunPortStr(port string) bool {
	return port == "3478" || port == "5349" || (len(port) == 5 && port >= "19302" && port <= "19309")
}

func splitHostPortLoose(target string) (host string, port string) {
	s := strings.TrimSpace(target)
	if s == "" {
		return "", ""
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		return strings.ToLower(strings.Trim(h, "[]")), p
	}
	// Handle legacy unbracketed IPv6+port rows (e.g. >7 colons or known STUN/UDP suffix ports).
	if strings.Count(s, ":") >= 2 && !strings.HasPrefix(s, "[") {
		if idx := strings.LastIndex(s, ":"); idx > 0 && idx < len(s)-1 {
			maybeHost := s[:idx]
			maybePort := s[idx+1:]
			if isAllDigits(maybePort) && (strings.Count(s, ":") > 7 || isStunPortStr(maybePort)) {
				if net.ParseIP(maybeHost) != nil {
					return strings.ToLower(maybeHost), maybePort
				}
			}
		}
	}
	trimmed := strings.Trim(s, "[]")
	if net.ParseIP(trimmed) != nil {
		return strings.ToLower(trimmed), ""
	}
	if idx := strings.LastIndex(s, ":"); idx > 0 && idx < len(s)-1 {
		maybePort := s[idx+1:]
		if isAllDigits(maybePort) {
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
		"makersuite.google.com", "alkalimakersuite-pa.clients6.google.com", "gemini.gstatic.com",
		"bard.google.com", "notebooklm.google.com",
		"daily-cloudcode-pa.googleapis.com", "aicode.googleapis.com", "jetski-webchannel.googleapis.com",
		"perplexity.ai", "x.ai", "grok.com",
		"cursor.sh", "cursor.com", "cursorapi.com",
		"deepseek.com", "copilot.microsoft.com", "githubcopilot.com",
		"poe.com", "huggingface.co", "midjourney.com", "cohere.ai", "mistral.ai",
		"meta.ai", "immersivetranslate.com", "context7.com", "models.dev",
		"muse.ai", "initapi.ai", "chatflowsai.com",
	}
	googleSuffixes = []string{
		"google.com", "googleapis.com", "gstatic.com", "googleusercontent.com",
		"googlevideo.com", "youtube.com", "youtu.be", "ytimg.com", "ggpht.com",
		"gvt1.com", "gvt2.com", "gvt3.com", "android.com", "withgoogle.com",
		"1e100.net", "googlezip.net", "appspot.com", "firebaseio.com", "pki.goog",
		"google-analytics.com", "googletagmanager.com", "doubleclick.net", "doubleclick-cn.net",
		"googlesyndication.com", "google.fastly-edge.com",
	}
	appleSuffixes = []string{
		"apple.com", "apple.cn", "icloud.com", "icloud.com.cn", "icloud-content.com",
		"mzstatic.com", "itunes.com", "cdn-apple.com", "aaplimg.com", "apple-dns.net",
		"apple.news", "me.com", "mac.com", "apple-cloudkit.com", "safebrowsing.apple",
		"apple-relay.cloudflare.com", "apple-relay.fastly-edge.com",
	}
	microsoftSuffixes = []string{
		"microsoft.com", "microsoftonline.com", "live.com", "office.com", "officeppe.com",
		"officeapps.live.com", "msn.com", "msn.cn", "bing.com", "bing.net", "bingapis.com",
		"windows.com", "windowsupdate.com", "skype.com", "visualstudio.com",
		"azure.com", "azureedge.net", "msftconnecttest.com", "msftncsi.com",
		"msftauth.net", "msftstatic.com", "sfx.ms", "clarity.ms", "appcenter.ms",
		"cloud.microsoft", "static.microsoft",
	}
	devSuffixes = []string{
		"github.com", "githubusercontent.com", "githubassets.com", "github.io",
		"docker.com", "npmjs.org", "pypi.org", "pythonhosted.org", "gitlab.com",
		"jsdelivr.net", "unpkg.com", "cdnjs.cloudflare.com", "cdnjs.com",
		"supabase.co", "jetbrains.com.cn", "mathworks.com", "nodejs.org", "kali.download",
		"sentry.io", "datadoghq.com", "zotero.org",
	}
	telegramSuffixes = []string{
		"telegram.org", "t.me", "tdesktop.com", "telegra.ph",
		"telesco.pe", "telegram.me", "tg.dev", "contest.com",
	}
	metaSocialSuffixes = []string{
		"whatsapp.net", "whatsapp.com", "facebook.com", "fbcdn.net", "fbsbx.com",
		"instagram.com", "cdninstagram.com", "threads.net", "meta.com",
		"discord.com", "discordapp.com", "discordapp.net", "discord.gg",
		"twitter.com", "x.com", "twimg.com", "signal.org",
		"tiktok.com", "tiktokv.com", "tiktokcdn.com", "byteoversea.com",
	}
	cnSuffixes = []string{
		"qq.com", "idqqimg.com", "weixinbridge.com", "wechatos.net", "cdn-go.cn",
		"163.com", "126.net", "baidu.com", "bcebos.com", "bilibili.com", "hdslb.com",
		"sogou.com", "aliyuncs.com", "myhuaweicloud.com",
	}
	mailSuffixes = []string{
		"proton.me", "exmail.wechatos.net", "appleimap.163.com",
		"imap.gmail.com", "smtp.gmail.com",
	}
	dnsSuffixes = []string{
		"dns.google", "dns.quad9.net", "cloudflare-dns.com", "dns.cloudflare.com",
		"one.one.one.one", "doh.pub", "dns.alidns.com", "doh.opendns.com",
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
		if matchDomainSuffix(host, microsoftSuffixes) {
			add("microsoft")
		}
		if matchDomainSuffix(host, devSuffixes) {
			add("dev")
		}
		if matchDomainSuffix(host, telegramSuffixes) {
			add("telegram")
		}
		if matchDomainSuffix(host, metaSocialSuffixes) {
			add("social")
		}
		if strings.HasSuffix(host, ".cn") || matchDomainSuffix(host, cnSuffixes) {
			add("cn")
		}
		if matchDomainSuffix(host, mailSuffixes) || strings.HasPrefix(host, "imap.") || strings.HasPrefix(host, "smtp.") || strings.HasPrefix(host, "mail.") {
			add("mail")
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
		for _, ipNet := range appleCIDRs {
			if ipNet.Contains(parsedIP) {
				add("apple")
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
	if port == "110" || port == "143" || port == "465" || port == "587" || port == "993" || port == "995" {
		add("mail")
	}

	// UDP hole punching / STUN / TURN / WebRTC / P2P detection.
	// Note: proto == "udp" with empty port means :443/:80 QUIC (stripped by logtail), NOT UDP hole punching.
	isStunPort := isStunPortStr(port)
	isStunHost := !isIP && (strings.HasPrefix(host, "stun.") || strings.HasPrefix(host, "turn.") ||
		strings.Contains(host, ".stun.") || strings.Contains(host, ".turn.") ||
		strings.HasPrefix(host, "ice.") || strings.Contains(host, "stunserver"))
	isGenericUDP := proto == "udp" && port != "" && port != "53" && port != "853" && port != "443" && port != "80" && port != "123"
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
