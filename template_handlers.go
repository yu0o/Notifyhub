package main

import (
	"net/http"
	"strings"
)

type templateRequest struct {
	Name       string `json:"name"`
	MatchKey   string `json:"match_key"`
	MatchValue string `json:"match_value"`
	Title      string `json:"title"`
	Body       string `json:"body"`
}

func (a *App) handleTemplates(w http.ResponseWriter, r *http.Request, _ *session) {
	path := strings.TrimPrefix(r.URL.Path, "/api/templates")
	path = strings.Trim(path, "/")

	if r.Method == http.MethodGet && path == "" {
		st := a.store.snapshot()
		writeJSON(w, http.StatusOK, templatesView(st.CustomTemplates))
		return
	}

	if r.Method == http.MethodPost && path == "" {
		var req templateRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请求格式错误"})
			return
		}
		req.Name = strings.TrimSpace(req.Name)
		req.MatchKey = strings.TrimSpace(req.MatchKey)
		req.MatchValue = strings.TrimSpace(req.MatchValue)
		req.Title = strings.TrimSpace(req.Title)
		req.Body = strings.TrimSpace(req.Body)
		if req.Name == "" || len([]rune(req.Name)) > 40 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "模板名称需为 1-40 个字符"})
			return
		}
		if req.MatchKey == "" || len([]rune(req.MatchKey)) > 120 || strings.ContainsAny(req.MatchKey, " \t\r\n") {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "匹配字段不能为空，且不能包含空格"})
			return
		}
		if len([]rune(req.MatchValue)) > 200 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "匹配值不能超过 200 个字符"})
			return
		}
		if len([]rune(req.Title)) > 200 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "标题模板不能超过 200 个字符"})
			return
		}
		if req.Body == "" || len([]rune(req.Body)) > 5000 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "正文模板需为 1-5000 个字符"})
			return
		}

		st := a.store.snapshot()
		if len(st.CustomTemplates) >= 30 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "自定义模板最多 30 个"})
			return
		}
		for _, existing := range st.CustomTemplates {
			if strings.EqualFold(existing.Name, req.Name) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "模板名称已存在"})
				return
			}
		}
		id := randomToken(8)
		for {
			exists := false
			for _, existing := range a.store.snapshot().CustomTemplates {
				if existing.ID == id {
					exists = true
					break
				}
			}
			if !exists {
				break
			}
			id = randomToken(8)
		}
		item := CustomTemplate{ID: id, Name: req.Name, MatchKey: req.MatchKey, MatchValue: req.MatchValue, Title: req.Title, Body: req.Body}
		if err := a.store.update(func(st *State) error {
			st.CustomTemplates = append(append([]CustomTemplate{}, st.CustomTemplates...), item)
			st.Schema = 4
			return nil
		}); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存模板失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "template": item})
		return
	}

	if r.Method == http.MethodDelete && path != "" {
		id := path
		if len([]rune(id)) > 40 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "模板 ID 无效"})
			return
		}
		found := false
		if err := a.store.update(func(st *State) error {
			kept := make([]CustomTemplate, 0, len(st.CustomTemplates))
			for _, item := range st.CustomTemplates {
				if item.ID == id {
					found = true
					continue
				}
				kept = append(kept, item)
			}
			st.CustomTemplates = kept
			return nil
		}); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "删除模板失败"})
			return
		}
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "模板不存在"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}

	writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
}
