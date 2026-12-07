package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

// DomainHit is a single parsed domain access record from Xray access.log.
type DomainHit struct {
	Date     string
	Email    string
	ClientIP string
	Domain   string
	Proto    string
	Outbound string
	UnixSec  int64
}

// DefaultLogBatchBytes bounds a single incremental access.log read chunk to keep memory flat.
const DefaultLogBatchBytes int64 = 4 << 20

// ParseAccessLogLine parses one Xray access log line into a DomainHit.
// Returns (hit, true) when the line contains a client email and destination.
func ParseAccessLogLine(line string, loc *time.Location) (DomainHit, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.Contains(line, "api -> api") || strings.Contains(line, "api >> api") {
		return DomainHit{}, false
	}
	parts := strings.Fields(line)
	if len(parts) < 4 {
		return DomainHit{}, false
	}

	if loc == nil {
		loc = time.Local
	}
	ts, err := time.ParseInLocation("2006/01/02 15:04:05.999999", parts[0]+" "+parts[1], loc)
	if err != nil {
		ts, err = time.ParseInLocation("2006/01/02 15:04:05", parts[0]+" "+parts[1], loc)
		if err != nil {
			return DomainHit{}, false
		}
	}

	var srcAddr, toAddr, outbound, email string
	accepted := false
	for i := 2; i < len(parts); i++ {
		p := parts[i]
		switch {
		case p == "from" && i+1 < len(parts):
			srcAddr = parts[i+1]
		case (p == "accepted" || p == "rejected") && i+1 < len(parts):
			accepted = p == "accepted"
			toAddr = parts[i+1]
		case p == "email:" && i+1 < len(parts):
			email = strings.TrimSpace(parts[i+1])
		case strings.HasSuffix(p, "]"):
			outbound = strings.TrimPrefix(strings.TrimSuffix(p, "]"), "[")
		}
	}
	if email == "" || toAddr == "" {
		return DomainHit{}, false
	}
	domain, proto := normalizeTargetDomain(toAddr)
	if domain == "" {
		return DomainHit{}, false
	}
	clientIP := ""
	if accepted && srcAddr != "" {
		clientIP = parseSourceClientIP(srcAddr)
	}
	return DomainHit{
		Date:     ts.In(loc).Format("2006-01-02"),
		Email:    email,
		ClientIP: clientIP,
		Domain:   domain,
		Proto:    proto,
		Outbound: outbound,
		UnixSec:  ts.Unix(),
	}, true
}

func parseSourceClientIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "unix:") {
		return ""
	}
	for _, prefix := range []string{"tcp:", "udp:"} {
		s = strings.TrimPrefix(s, prefix)
	}
	clean := normalizeClientIP(s)
	ip := net.ParseIP(clean)
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
		return ""
	}
	return ip.String()
}

func normalizeTargetDomain(raw string) (string, string) {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "/"))
	proto := ""
	for _, prefix := range []string{"tcp:", "udp:", "unix:"} {
		if strings.HasPrefix(s, prefix) {
			proto = strings.TrimSuffix(prefix, ":")
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	if s == "" {
		return "", proto
	}
	if host, port, err := net.SplitHostPort(s); err == nil {
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" {
			return "", proto
		}
		if port != "" && port != "443" && port != "80" {
			if strings.Contains(host, ":") {
				return "[" + host + "]:" + port, proto
			}
			return host + ":" + port, proto
		}
		return host, proto
	}
	return strings.ToLower(strings.Trim(s, "[]")), proto
}

// TailAccessLog reads newly appended lines from path using the persisted cursor,
// resetting the offset when Xray logs are truncated or rotated.
func TailAccessLog(path string, cursor LogCursor, loc *time.Location) ([]DomainHit, LogCursor, error) {
	hits, next, _, err := TailAccessLogChunk(path, cursor, loc, 0)
	return hits, next, err
}

// TailAccessLogChunk reads up to maxBytes (unlimited if <= 0) of newly appended lines
// from path and returns (hits, nextCursor, hasMore, err).
func TailAccessLogChunk(path string, cursor LogCursor, loc *time.Location, maxBytes int64) ([]DomainHit, LogCursor, bool, error) {
	if path == "" {
		return nil, cursor, false, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, cursor, false, nil
		}
		return nil, cursor, false, err
	}

	inode := fileInode(info)
	size := info.Size()
	offset := cursor.Offset
	if (cursor.Inode != 0 && inode != 0 && inode != cursor.Inode) || size < offset {
		offset = 0
	}
	if size == offset {
		cursor.Inode = inode
		return nil, cursor, false, nil
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, cursor, false, err
	}
	defer f.Close()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, cursor, false, err
		}
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var hits []DomainHit
	consumed := offset
	hasMore := false
	for {
		if maxBytes > 0 && (consumed-offset) >= maxBytes {
			hasMore = consumed < size
			break
		}
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			// Wait for newline on a partially flushed final line.
			if !strings.HasSuffix(line, "\n") && errors.Is(err, io.EOF) {
				break
			}
			consumed += int64(len(line))
			if hit, ok := ParseAccessLogLine(line, loc); ok {
				hits = append(hits, hit)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return hits, LogCursor{Path: path, Inode: inode, Offset: consumed}, false, err
		}
	}

	return hits, LogCursor{Path: path, Inode: inode, Offset: consumed}, hasMore, nil
}
