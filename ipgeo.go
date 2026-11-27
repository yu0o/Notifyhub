package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type ipJob struct {
	MessageID int64
	IP        string
}

var ipHeaderNames = []string{
	"CF-Connecting-IP",
	"True-Client-IP",
	"EO-Connecting-IP",
	"Ali-CDN-Real-IP",
	"X-Real-IP",
	"X-Client-IP",
	"X-Original-IP",
	"X-Forwarded-Client-IP",
	"X-Original-Forwarded-For",
	"X-Real-Forwarded-For",
	"X-Cluster-Client-IP",
	"X-ProxyUser-Ip",
	"Fastly-Client-IP",
	"CloudFront-Viewer-Address",
	"X-True-IP",
	"Forwarded",
	"X-Forwarded-For",
}

type ipDebugInfo struct {
	At            string `json:"at"`
	SourceIP      string `json:"source_ip"`
	MatchedHeader string `json:"matched_header"`
	CustomHeader  string `json:"custom_header"`
	Headers       string `json:"headers"`
}

func (a *App) recordIPDebug(r *http.Request, sourceIP, matched, custom string) {
	names := append([]string{}, ipHeaderNames...)
	if custom != "" && custom != "auto" {
		names = append([]string{custom}, names...)
	}
	seen := map[string]bool{}
	var lines []string
	for _, name := range names {
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if value := strings.TrimSpace(r.Header.Get(name)); value != "" {
			lines = append(lines, name+": "+value)
		}
	}
	// Also record vendor headers that are not in the known list, so a custom
	// CDN header can be identified from the panel.
	for name := range r.Header {
		lower := strings.ToLower(name)
		if seen[lower] || lower == "cookie" || lower == "authorization" {
			continue
		}
		if !containsAny(lower, "ip", "real", "client", "forward", "cdn", "edge", "true") {
			continue
		}
		seen[lower] = true
		if value := strings.TrimSpace(r.Header.Get(name)); value != "" {
			lines = append(lines, name+": "+value)
		}
	}
	sort.Strings(lines)
	if strings.TrimSpace(r.RemoteAddr) != "" {
		lines = append(lines, "RemoteAddr: "+r.RemoteAddr)
	}
	headers := strings.Join(lines, "\n")
	if headers == "" {
		headers = "没有收到 IP 相关请求头"
	}
	a.ipDbgMu.Lock()
	a.ipDbg = ipDebugInfo{At: nowString(), SourceIP: sourceIP, MatchedHeader: matched, CustomHeader: custom, Headers: headers}
	a.ipDbgMu.Unlock()
}

func (a *App) ipDebugSnapshot() ipDebugInfo {
	a.ipDbgMu.RLock()
	defer a.ipDbgMu.RUnlock()
	return a.ipDbg
}

var geoClient = &http.Client{Timeout: 7 * time.Second}

type ipWhoResponse struct {
	Success    bool   `json:"success"`
	Message    string `json:"message"`
	Country    string `json:"country"`
	Region     string `json:"region"`
	City       string `json:"city"`
	Connection struct {
		ISP string `json:"isp"`
		Org string `json:"org"`
	} `json:"connection"`
}

type ipSbResponse struct {
	Country      string `json:"country"`
	Province     string `json:"province"`
	City         string `json:"city"`
	ISP          string `json:"isp"`
	Organization string `json:"organization"`
}

func (a *App) backfillIP() {
	list, err := a.msgs.ListUnresolvedIP(20)
	if err != nil {
		log.Printf("ip backfill: %v", err)
		return
	}
	for _, msg := range list {
		a.ipQueue <- ipJob{MessageID: msg.ID, IP: msg.SourceIP}
	}
}

func (a *App) ipWorker() {
	for job := range a.ipQueue {
		a.resolveMessageIP(job.MessageID, job.IP)
	}
}

func (a *App) enqueueIP(id int64, ip string) {
	if strings.TrimSpace(ip) == "" {
		return
	}
	select {
	case a.ipQueue <- ipJob{MessageID: id, IP: ip}:
	default:
		_ = a.msgs.UpdateIP(id, "", "", "归属地查询队列已满")
	}
}

func (a *App) resolveMessageIP(id int64, ip string) {
	location, isp, err := a.geoLookup(ip)
	if err != nil {
		_ = a.msgs.UpdateIP(id, "", "", truncateRunes(err.Error(), 120))
		return
	}
	_ = a.msgs.UpdateIP(id, location, isp, "")
}

func (a *App) geoLookup(rawIP string) (string, string, error) {
	ip := normalizeIP(rawIP)
	if ip == "" {
		return "", "", errors.New("无效 IP")
	}
	if isLANIP(net.ParseIP(ip)) {
		return "内网地址", "", nil
	}

	if cached, err := a.msgs.GetIPCache(ip); err == nil && cached != nil {
		if t, err := time.Parse(time.RFC3339Nano, cached.ResolvedAt); err == nil {
			age := time.Since(t)
			if cached.Error == "" && age < 24*time.Hour {
				return cached.Location, cached.ISP, nil
			}
			if cached.Error != "" && age < 10*time.Minute {
				return "", "", errors.New(cached.Error)
			}
		}
	}

	location, isp, err := lookupIPWho(ip)
	if err != nil {
		location, isp, err = lookupIPSb(ip)
	}
	now := nowString()
	if err != nil {
		_ = a.msgs.SaveIPCache(IPCache{IP: ip, ResolvedAt: now, Error: err.Error()})
		return "", "", err
	}
	_ = a.msgs.SaveIPCache(IPCache{IP: ip, Location: location, ISP: isp, ResolvedAt: now})
	return location, isp, nil
}

func lookupIPWho(ip string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	endpoint := "https://ipwho.is/" + url.PathEscape(ip) + "?lang=zh-CN"
	body, err := getJSON(ctx, endpoint)
	if err != nil {
		return "", "", err
	}
	var r ipWhoResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return "", "", fmt.Errorf("ipwho.is 返回格式错误")
	}
	if !r.Success {
		msg := firstNonEmpty(r.Message, "ipwho.is 查询失败")
		return "", "", errors.New(msg)
	}
	location := joinLocation(r.Country, r.Region, r.City)
	if location == "" {
		return "", "", errors.New("ipwho.is 未返回归属地")
	}
	return location, firstNonEmpty(r.Connection.ISP, r.Connection.Org), nil
}

func lookupIPSb(ip string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	endpoint := "https://api.ip.sb/geoip/" + url.PathEscape(ip)
	body, err := getJSON(ctx, endpoint)
	if err != nil {
		return "", "", err
	}
	var r ipSbResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return "", "", fmt.Errorf("ip.sb 返回格式错误")
	}
	location := joinLocation(r.Country, r.Province, r.City)
	if location == "" {
		return "", "", errors.New("ip.sb 未返回归属地")
	}
	return location, firstNonEmpty(r.ISP, r.Organization), nil
}

func getJSON(ctx context.Context, endpoint string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "NotifyHub-Lite/2.1")
	req.Header.Set("Accept", "application/json")
	resp, err := geoClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("归属地接口 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	return body, nil
}

func joinLocation(parts ...string) string {
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if len(out) > 0 && out[len(out)-1] == p {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, " · ")
}

func normalizeIP(value string) string {
	value = strings.TrimSpace(value)
	value = strings.Trim(value, "\"")
	value = strings.TrimPrefix(value, "for=")
	value = strings.TrimSpace(strings.Split(value, ";")[0])
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.Trim(value, "[]")
	ip := net.ParseIP(value)
	if ip == nil {
		return ""
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.String()
}

func isLANIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
	}
	return false
}
