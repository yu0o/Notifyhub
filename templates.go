package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// CustomTemplate is a user-defined formatter. MatchKey supports dotted paths
// such as "event" or "data.type"; MatchValue is optional and matches exactly
// first, then by substring.
type CustomTemplate struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	MatchKey   string `json:"match_key"`
	MatchValue string `json:"match_value"`
	Title      string `json:"title"`
	Body       string `json:"body"`
}

type BuiltinTemplateInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

var builtinTemplateList = []BuiltinTemplateInfo{
	{ID: "wecom", Name: "企业微信机器人", Description: "msgtype = text / markdown / news / template_card"},
	{ID: "dingtalk", Name: "钉钉机器人", Description: "msgtype = text / markdown / link / actionCard / feedCard"},
	{ID: "feishu", Name: "飞书机器人", Description: "msg_type = text / post，或交互式卡片"},
	{ID: "slack", Name: "Slack", Description: "text、blocks、attachments"},
	{ID: "grafana", Name: "Grafana 告警", Description: "alerts + status / commonLabels"},
	{ID: "alertmanager", Name: "Alertmanager", Description: "alerts + groupKey / receiver"},
	{ID: "uptime-kuma", Name: "Uptime Kuma", Description: "heartbeat 心跳结构"},
	{ID: "github", Name: "GitHub 事件", Description: "repository / issue / pull_request / commits"},
	{ID: "generic", Name: "通用 JSON", Description: "其他 JSON、表单和纯文本"},
}

type templateResult struct {
	ID      string
	Name    string
	Subject string
	Body    string
}

func templatesView(custom []CustomTemplate) map[string]any {
	if custom == nil {
		custom = []CustomTemplate{}
	}
	return map[string]any{
		"builtins": builtinTemplateList,
		"custom":   custom,
	}
}

func templatePlaceholderRegexp() *regexp.Regexp {
	return regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)
}

func renderTemplatedPayload(m map[string]any, custom []CustomTemplate, githubEvent string) templateResult {
	for _, tpl := range custom {
		if customTemplateMatches(m, tpl) {
			return renderCustomTemplate(tpl, m)
		}
	}

	if strings.TrimSpace(githubEvent) != "" || mapValue(m, "repository") != nil {
		return formatGitHub(m, githubEvent)
	}
	if mapValue(m, "heartbeat") != nil {
		return formatUptimeKuma(m)
	}
	if _, ok := m["alerts"]; ok {
		if m["groupKey"] != nil || m["receiver"] != nil || m["version"] != nil {
			return formatAlertmanager(m)
		}
		return formatGrafana(m)
	}
	if msgType := nestedString(m, "msg_type"); msgType != "" {
		return formatFeishu(m, msgType)
	}
	if (mapValue(m, "header") != nil && sliceValue(m, "elements") != nil) || nestedString(m, "schema") == "2.0" {
		return formatFeishu(m, "interactive")
	}
	if typ, ok := m["msgtype"].(string); ok && strings.TrimSpace(typ) != "" {
		lower := strings.ToLower(strings.TrimSpace(typ))
		switch lower {
		case "actioncard", "feedcard", "link":
			return formatDingTalk(m, lower)
		case "markdown":
			if nestedString(m, "markdown", "title") != "" {
				return formatDingTalk(m, lower)
			}
			return formatWeCom(m, lower)
		default:
			return formatWeCom(m, lower)
		}
	}
	if sliceValue(m, "blocks") != nil || sliceValue(m, "attachments") != nil {
		return formatSlack(m)
	}
	return formatGeneric(m)
}

func formatGeneric(m map[string]any) templateResult {
	body := renderPayloadMap(m)
	subject := firstString(m, "subject", "title", "alert", "name", "summary", "event")
	return templateResult{ID: "generic", Name: "通用 JSON", Subject: subject, Body: body}
}

func formatWeCom(m map[string]any, typ string) templateResult {
	name := "企业微信机器人"
	var b strings.Builder
	b.WriteString(name)
	if typ != "" {
		b.WriteString(" · " + typ)
	}
	b.WriteString("\n\n")
	subject := ""

	switch typ {
	case "text":
		content := nestedString(m, "text", "content")
		subject = firstLine(content)
		appendField(&b, "内容", content)
	case "markdown":
		content := nestedString(m, "markdown", "content")
		subject = firstLine(content)
		appendField(&b, "内容", content)
	case "news":
		articles := nestedSlice(m, "news", "articles")
		if len(articles) > 0 {
			subject = nestedString(asMap(articles[0]), "title")
		}
		for i, item := range articles {
			am := asMap(item)
			fmt.Fprintf(&b, "%d. %s\n", i+1, firstNonEmpty(nestedString(am, "title"), "未命名文章"))
			appendIndentedField(&b, "描述", nestedString(am, "description"))
			appendIndentedField(&b, "链接", nestedString(am, "url"))
		}
	case "template_card":
		card := mapValue(m, "template_card")
		main := mapValue(card, "main_title")
		subject = nestedString(main, "title")
		appendField(&b, "主标题", nestedString(main, "title"))
		appendField(&b, "副标题", nestedString(main, "desc"))
		appendField(&b, "提示", nestedString(card, "sub_title_text"))
		action := mapValue(card, "card_action")
		appendField(&b, "链接", nestedString(action, "url"))
	default:
		appendField(&b, "内容", firstNonEmpty(nestedString(m, "text", "content"), nestedString(m, "markdown", "content")))
	}
	if strings.TrimSpace(b.String()) == name || strings.TrimSpace(b.String()) == name+" · "+typ {
		appendField(&b, "原始内容", renderPayloadMap(m))
	}
	return templateResult{ID: "wecom", Name: name, Subject: subject, Body: strings.TrimSpace(b.String())}
}

func formatDingTalk(m map[string]any, typ string) templateResult {
	name := "钉钉机器人"
	var b strings.Builder
	b.WriteString(name)
	if typ != "" {
		b.WriteString(" · " + typ)
	}
	b.WriteString("\n\n")
	subject := ""

	switch typ {
	case "text":
		content := nestedString(m, "text", "content")
		subject = firstLine(content)
		appendField(&b, "内容", content)
	case "markdown":
		title := nestedString(m, "markdown", "title")
		subject = title
		appendField(&b, "标题", title)
		appendField(&b, "内容", nestedString(m, "markdown", "text"))
	case "link":
		title := nestedString(m, "link", "title")
		subject = title
		appendField(&b, "标题", title)
		appendField(&b, "内容", nestedString(m, "link", "text"))
		appendField(&b, "链接", nestedString(m, "link", "messageUrl"))
	case "actioncard":
		card := mapValue(m, "actionCard")
		title := nestedString(card, "title")
		subject = title
		appendField(&b, "标题", title)
		appendField(&b, "内容", nestedString(card, "text"))
		appendField(&b, "按钮", nestedString(card, "singleTitle"))
		appendField(&b, "按钮链接", nestedString(card, "singleURL"))
	case "feedcard":
		links := nestedSlice(m, "feedCard", "links")
		if len(links) > 0 {
			subject = nestedString(asMap(links[0]), "title")
		}
		for i, item := range links {
			lm := asMap(item)
			fmt.Fprintf(&b, "%d. %s\n", i+1, firstNonEmpty(nestedString(lm, "title"), "未命名链接"))
			appendIndentedField(&b, "链接", nestedString(lm, "messageURL"))
		}
	default:
		appendField(&b, "内容", renderPayloadMap(m))
	}
	return templateResult{ID: "dingtalk", Name: name, Subject: subject, Body: strings.TrimSpace(b.String())}
}

func formatFeishu(m map[string]any, msgType string) templateResult {
	name := "飞书机器人"
	var b strings.Builder
	b.WriteString(name)
	if msgType != "" {
		b.WriteString(" · " + msgType)
	}
	b.WriteString("\n\n")
	subject := ""

	switch strings.ToLower(msgType) {
	case "text":
		content := nestedString(m, "content", "text")
		subject = firstLine(content)
		appendField(&b, "内容", content)
	case "post":
		post := mapValue(m, "content", "post", "zh_cn")
		title := nestedString(post, "title")
		subject = title
		appendField(&b, "标题", title)
		var lines []string
		for _, row := range nestedSlice(post, "content") {
			for _, item := range asSlice(row) {
				element := asMap(item)
				text := firstNonEmpty(nestedString(element, "text"), nestedString(element, "content"))
				if text != "" {
					lines = append(lines, text)
				}
				if href := nestedString(element, "href"); href != "" {
					lines = append(lines, href)
				}
			}
		}
		appendField(&b, "内容", strings.Join(lines, "\n"))
	case "interactive":
		header := mapValue(m, "header")
		title := nestedString(header, "title", "content")
		subject = title
		appendField(&b, "标题", title)
		var lines []string
		for _, item := range sliceValue(m, "elements") {
			text := feishuElementText(item)
			if text != "" {
				lines = append(lines, text)
			}
		}
		appendField(&b, "内容", strings.Join(lines, "\n"))
	default:
		appendField(&b, "内容", firstNonEmpty(nestedString(m, "content", "text"), renderPayloadMap(m)))
	}
	return templateResult{ID: "feishu", Name: name, Subject: subject, Body: strings.TrimSpace(b.String())}
}

func feishuElementText(item any) string {
	em := asMap(item)
	if em == nil {
		return ""
	}
	if text := nestedString(em, "text", "content"); text != "" {
		return text
	}
	if content := nestedString(em, "content"); content != "" {
		return content
	}
	return ""
}

func formatSlack(m map[string]any) templateResult {
	name := "Slack"
	var b strings.Builder
	b.WriteString("Slack 消息\n\n")
	subject := firstLine(nestedString(m, "text"))
	appendField(&b, "文本", nestedString(m, "text"))

	for i, item := range sliceValue(m, "attachments") {
		am := asMap(item)
		if am == nil {
			continue
		}
		fmt.Fprintf(&b, "附件 %d\n", i+1)
		if title := nestedString(am, "title"); title != "" {
			subject = firstNonEmpty(subject, title)
			appendIndentedField(&b, "标题", title)
		}
		appendIndentedField(&b, "内容", nestedString(am, "text"))
		appendIndentedField(&b, "链接", nestedString(am, "title_link"))
	}
	return templateResult{ID: "slack", Name: name, Subject: subject, Body: strings.TrimSpace(b.String())}
}

func formatGrafana(m map[string]any) templateResult {
	name := "Grafana 告警"
	status := nestedString(m, "status")
	var b strings.Builder
	b.WriteString(name)
	if status != "" {
		b.WriteString(" · " + readableValue("状态", status))
	}
	b.WriteString("\n\n")
	subject := firstNonEmpty(nestedString(m, "title"), nestedString(m, "commonLabels", "alertname"))
	appendField(&b, "标题", nestedString(m, "title"))
	appendField(&b, "状态", readableValue("状态", status))
	appendField(&b, "摘要", nestedString(m, "message"))
	appendField(&b, "告警数量", fmt.Sprintf("%d", len(sliceValue(m, "alerts"))))
	appendAlerts(&b, m)
	return templateResult{ID: "grafana", Name: name, Subject: subject, Body: strings.TrimSpace(b.String())}
}

func formatAlertmanager(m map[string]any) templateResult {
	name := "Alertmanager"
	var b strings.Builder
	b.WriteString("Alertmanager\n\n")
	subject := firstNonEmpty(nestedString(m, "commonLabels", "alertname"), nestedString(m, "groupLabels", "alertname"))
	appendField(&b, "状态", readableValue("状态", nestedString(m, "status")))
	appendField(&b, "接收器", nestedString(m, "receiver"))
	appendField(&b, "告警数量", fmt.Sprintf("%d", len(sliceValue(m, "alerts"))))
	appendAlerts(&b, m)
	return templateResult{ID: "alertmanager", Name: name, Subject: subject, Body: strings.TrimSpace(b.String())}
}

func appendAlerts(b *strings.Builder, m map[string]any) {
	for i, item := range sliceValue(m, "alerts") {
		am := asMap(item)
		if am == nil {
			continue
		}
		fmt.Fprintf(b, "告警 %d\n", i+1)
		appendIndentedField(b, "名称", firstNonEmpty(nestedString(am, "labels", "alertname"), nestedString(am, "labels", "alert_name")))
		appendIndentedField(b, "状态", readableValue("状态", nestedString(am, "status")))
		appendIndentedField(b, "摘要", nestedString(am, "annotations", "summary"))
		appendIndentedField(b, "详情", nestedString(am, "annotations", "description"))
		appendIndentedField(b, "开始时间", nestedString(am, "startsAt"))
		appendIndentedField(b, "链接", firstNonEmpty(nestedString(am, "dashboardURL"), nestedString(am, "generatorURL")))
	}
}

func formatUptimeKuma(m map[string]any) templateResult {
	hb := mapValue(m, "heartbeat")
	name := firstNonEmpty(nestedString(hb, "name"), "Uptime Kuma 监控")
	var b strings.Builder
	b.WriteString("Uptime Kuma\n\n")
	status := "未知"
	if v, ok := lookupAny(hb, "status"); ok {
		switch scalarString(v) {
		case "1":
			status = "正常"
		case "0":
			status = "故障"
		default:
			status = scalarString(v)
		}
	}
	subject := name + " · " + status
	appendField(&b, "监控", name)
	appendField(&b, "状态", status)
	appendField(&b, "消息", nestedString(hb, "msg"))
	appendField(&b, "地址", nestedString(hb, "url"))
	appendField(&b, "时间", readableValue("时间", nestedString(hb, "time")))
	return templateResult{ID: "uptime-kuma", Name: "Uptime Kuma", Subject: subject, Body: strings.TrimSpace(b.String())}
}

func formatGitHub(m map[string]any, event string) templateResult {
	repo := nestedString(m, "repository", "full_name")
	action := nestedString(m, "action")
	if event == "" {
		switch {
		case mapValue(m, "pull_request") != nil:
			event = "pull_request"
		case mapValue(m, "issue") != nil:
			event = "issues"
		case mapValue(m, "release") != nil:
			event = "release"
		case sliceValue(m, "commits") != nil:
			event = "push"
		}
	}
	subject := strings.TrimSpace(strings.Join(nonEmpty(repo, event, action), " · "))
	var b strings.Builder
	b.WriteString("GitHub 事件")
	if event != "" {
		b.WriteString(" · " + event)
	}
	b.WriteString("\n\n")
	appendField(&b, "仓库", repo)
	appendField(&b, "操作", action)
	appendField(&b, "发起人", nestedString(m, "sender", "login"))
	appendField(&b, "分支 / 标签", firstNonEmpty(nestedString(m, "ref"), nestedString(m, "release", "tag_name")))
	appendField(&b, "标题", firstNonEmpty(nestedString(m, "issue", "title"), nestedString(m, "pull_request", "title"), nestedString(m, "release", "name")))
	appendField(&b, "链接", firstNonEmpty(
		nestedString(m, "issue", "html_url"),
		nestedString(m, "pull_request", "html_url"),
		nestedString(m, "release", "html_url"),
		nestedString(m, "repository", "html_url"),
	))
	for i, item := range sliceValue(m, "commits") {
		cm := asMap(item)
		fmt.Fprintf(&b, "提交 %d\n", i+1)
		appendIndentedField(&b, "信息", nestedString(cm, "message"))
		appendIndentedField(&b, "作者", firstNonEmpty(nestedString(cm, "author", "name"), nestedString(cm, "author", "username")))
		appendIndentedField(&b, "链接", nestedString(cm, "url"))
	}
	return templateResult{ID: "github", Name: "GitHub 事件", Subject: subject, Body: strings.TrimSpace(b.String())}
}

func customTemplateMatches(m map[string]any, tpl CustomTemplate) bool {
	key := strings.TrimSpace(tpl.MatchKey)
	if key == "" {
		return false
	}
	value, ok := lookupAny(m, key)
	if !ok || value == nil {
		return false
	}
	expected := strings.TrimSpace(tpl.MatchValue)
	if expected == "" {
		return true
	}
	got := strings.TrimSpace(valueText(value))
	return strings.EqualFold(got, expected) || strings.Contains(strings.ToLower(got), strings.ToLower(expected))
}

func renderCustomTemplate(tpl CustomTemplate, m map[string]any) templateResult {
	subject := strings.TrimSpace(renderTemplateText(tpl.Title, m))
	if subject == "" {
		subject = firstString(m, "subject", "title", "alert", "name", "summary", "event")
	}
	body := strings.TrimSpace(renderTemplateText(tpl.Body, m))
	if body == "" {
		body = renderPayloadMap(m)
	}
	return templateResult{ID: tpl.ID, Name: firstNonEmpty(tpl.Name, "自定义模板"), Subject: subject, Body: body}
}

func renderTemplateText(tpl string, m map[string]any) string {
	return templatePlaceholderRegexp().ReplaceAllStringFunc(tpl, func(token string) string {
		sub := templatePlaceholderRegexp().FindStringSubmatch(token)
		if len(sub) != 2 {
			return ""
		}
		path := strings.TrimSpace(sub[1])
		path = strings.TrimPrefix(path, ".")
		if strings.EqualFold(path, "json") {
			data, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				return ""
			}
			return string(data)
		}
		value, ok := lookupAny(m, path)
		if !ok || value == nil {
			return ""
		}
		return valueText(value)
	})
}

func lookupAny(root any, path string) (any, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return root, true
	}
	path = strings.ReplaceAll(path, "[", ".")
	path = strings.ReplaceAll(path, "]", "")
	cur := root
	for _, segment := range strings.Split(path, ".") {
		if segment == "" {
			continue
		}
		switch val := cur.(type) {
		case map[string]any:
			next, ok := val[segment]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(segment)
			if err != nil || idx < 0 || idx >= len(val) {
				return nil, false
			}
			cur = val[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func mapValue(root any, path ...string) map[string]any {
	v, ok := lookupAny(root, strings.Join(path, "."))
	if !ok {
		return nil
	}
	m, _ := v.(map[string]any)
	return m
}

func sliceValue(root any, path ...string) []any {
	v, ok := lookupAny(root, strings.Join(path, "."))
	if !ok {
		return nil
	}
	s, _ := v.([]any)
	return s
}

func nestedString(root any, path ...string) string {
	v, ok := lookupAny(root, strings.Join(path, "."))
	if !ok || v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val)
	default:
		return strings.TrimSpace(scalarString(val))
	}
}

func nestedSlice(root any, path ...string) []any {
	return sliceValue(root, path...)
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func valueText(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(val)
	case bool:
		if val {
			return "是"
		}
		return "否"
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return inlineValue(v)
	}
}

func appendField(b *strings.Builder, label, value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	if strings.Contains(value, "\n") {
		fmt.Fprintf(b, "%s：\n", label)
		for _, line := range strings.Split(value, "\n") {
			fmt.Fprintf(b, "  %s\n", line)
		}
		return
	}
	fmt.Fprintf(b, "%s：%s\n", label, value)
}

func appendIndentedField(b *strings.Builder, label, value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	if strings.Contains(value, "\n") {
		fmt.Fprintf(b, "  %s：\n", label)
		for _, line := range strings.Split(value, "\n") {
			fmt.Fprintf(b, "    %s\n", line)
		}
		return
	}
	fmt.Fprintf(b, "  %s：%s\n", label, value)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
}

func nonEmpty(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, strings.TrimSpace(value))
		}
	}
	return out
}
