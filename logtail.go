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
	Domain   string
	Outbound string
	UnixSec  int64
}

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

	var toAddr, outbound, email string
	for i := 2; i < len(parts); i++ {
		p := parts[i]
		switch {
		case (p == "accepted" || p == "rejected") && i+1 < len(parts):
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
	domain := normalizeTargetDomain(toAddr)
	if domain == "" {
		return DomainHit{}, false
	}
	return DomainHit{
		Date:     ts.In(loc).Format("2006-01-02"),
		Email:    email,
		Domain:   domain,
		Outbound: outbound,
		UnixSec:  ts.Unix(),
	}, true
}

func normalizeTargetDomain(raw string) string {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "/"))
	for _, prefix := range []string{"tcp:", "udp:", "unix:"} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	if s == "" {
		return ""
	}
	if host, port, err := net.SplitHostPort(s); err == nil {
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" {
			return ""
		}
		if port != "" && port != "443" && port != "80" {
			return host + ":" + port
		}
		return host
	}
	return strings.ToLower(s)
}

// TailAccessLog reads newly appended lines from path using the persisted cursor,
// resetting the offset when Xray logs are truncated or rotated.
func TailAccessLog(path string, cursor LogCursor, loc *time.Location) ([]DomainHit, LogCursor, error) {
	if path == "" {
		return nil, cursor, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, cursor, nil
		}
		return nil, cursor, err
	}

	inode := fileInode(info)
	size := info.Size()
	offset := cursor.Offset
	if (cursor.Inode != 0 && inode != 0 && inode != cursor.Inode) || size < offset {
		offset = 0
	}
	if size == offset {
		cursor.Inode = inode
		return nil, cursor, nil
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, cursor, err
	}
	defer f.Close()

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, cursor, err
		}
	}

	reader := bufio.NewReaderSize(f, 64*1024)
	var hits []DomainHit
	consumed := offset
	for {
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
			return hits, LogCursor{Path: path, Inode: inode, Offset: consumed}, err
		}
	}

	return hits, LogCursor{Path: path, Inode: inode, Offset: consumed}, nil
}
