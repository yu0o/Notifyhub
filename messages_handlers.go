package main

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (a *App) handleMessages(w http.ResponseWriter, r *http.Request, _ *session) {
	path := strings.TrimPrefix(r.URL.Path, "/api/messages")
	if path == "" || path == "/" {
		a.listMessages(w, r)
		return
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			msg, err := a.msgs.Get(id)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, http.StatusOK, msg)
		case http.MethodDelete:
			if err := a.msgs.Delete(id); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "删除失败"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
		return
	}
	action := parts[1]
	switch action {
	case "forward":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if _, err := a.msgs.Get(id); err != nil {
			http.NotFound(w, r)
			return
		}
		cfg := a.store.snapshot().SMTP
		if cfg.Host == "" || cfg.From == "" || cfg.To == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请先配置 SMTP"})
			return
		}
		if err := a.msgs.MarkPending(id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "更新状态失败"})
			return
		}
		msg, err := a.msgs.Get(id)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取消息失败"})
			return
		}
		job := mailJob{MessageID: id, Subject: msg.Subject, Body: msg.Body, CreatedAt: time.Now()}
		select {
		case a.jobs <- job:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": true})
		default:
			_ = a.msgs.SetStatus(id, "failed", "发送队列已满，请稍后重试")
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "发送队列已满，请稍后重试"})
		}
	case "skip":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if err := a.msgs.MarkSkipped(id); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "更新状态失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

func (a *App) listMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	offset := 0
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			offset = n
		}
	}
	status := r.URL.Query().Get("status")
	query := r.URL.Query().Get("q")
	list, total, err := a.msgs.List(limit, offset, status, query)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取消息失败"})
		return
	}
	for i := range list {
		list[i].RawBody = ""
		list[i].Body = truncateRunes(list[i].Body, 240)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"messages": list,
		"total":    total,
		"limit":    limit,
		"offset":   offset,
	})
}

func (a *App) clientIP(r *http.Request, custom string) (string, string) {
	remote := normalizeIP(r.RemoteAddr)
	if custom != "" && custom != "auto" {
		if ip := firstValidIPExcept(r.Header.Get(custom), remote); ip != "" {
			return ip, custom
		}
	}
	for _, header := range ipHeaderNames {
		if header == "Forwarded" || header == "X-Forwarded-For" {
			continue
		}
		if ip := firstValidIPExcept(r.Header.Get(header), remote); ip != "" {
			return ip, header
		}
	}
	// Unknown CDN vendors: scan header names for an IP-looking custom header.
	names := make([]string, 0, len(r.Header))
	for name := range r.Header {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		lower := strings.ToLower(name)
		if lower == "x-forwarded-for" || lower == "forwarded" || lower == "cookie" || lower == "authorization" {
			continue
		}
		if !containsAny(lower, "ip", "real", "client", "forward", "cdn", "edge", "true") {
			continue
		}
		if ip := firstValidIPExcept(strings.Join(r.Header.Values(name), ","), remote); ip != "" {
			return ip, name
		}
	}
	if forwarded := r.Header.Get("Forwarded"); forwarded != "" {
		var candidates []string
		for _, entry := range strings.Split(forwarded, ",") {
			for _, part := range strings.Split(entry, ";") {
				part = strings.TrimSpace(part)
				if strings.HasPrefix(strings.ToLower(part), "for=") {
					if ip := normalizeIP(strings.TrimSpace(part[4:])); ip != "" {
						candidates = append(candidates, ip)
					}
				}
			}
		}
		if ip := pickCandidate(candidates, remote); ip != "" {
			return ip, "Forwarded"
		}
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		var candidates []string
		for _, part := range strings.Split(xff, ",") {
			if ip := normalizeIP(part); ip != "" {
				candidates = append(candidates, ip)
			}
		}
		if ip := pickCandidate(candidates, remote); ip != "" {
			return ip, "X-Forwarded-For"
		}
	}
	if remote != "" {
		return remote, "RemoteAddr"
	}
	return r.RemoteAddr, "RemoteAddr"
}

func containsAny(value string, parts ...string) bool {
	for _, part := range parts {
		if strings.Contains(value, part) {
			return true
		}
	}
	return false
}

func firstValidIPExcept(value, remote string) string {
	var candidates []string
	for _, part := range strings.Split(value, ",") {
		if ip := normalizeIP(part); ip != "" {
			candidates = append(candidates, ip)
		}
	}
	return pickCandidate(candidates, remote)
}

func pickCandidate(candidates []string, remote string) string {
	if len(candidates) == 0 {
		return ""
	}
	if remote != "" && candidates[0] == remote {
		for _, ip := range candidates[1:] {
			if ip != "" && ip != remote {
				return ip
			}
		}
		return ""
	}
	for _, ip := range candidates {
		if ip != "" && ip != remote {
			return ip
		}
	}
	return ""
}
