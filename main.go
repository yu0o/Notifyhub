package main

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

//go:embed web
var webFS embed.FS

const (
	sessionCookie = "nh_lite_session"
	sessionTTL    = 7 * 24 * time.Hour
	maxBody       = 256 << 10
	queueSize     = 128
)

var (
	tokenPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
	headerPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

type SMTPConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"`
	Auth     string `json:"auth"`
}

type State struct {
	Schema          int              `json:"schema"`
	AdminUser       string           `json:"admin_user"`
	PasswordHash    string           `json:"password_hash"`
	WebhookToken    string           `json:"webhook_token"`
	SMTP            SMTPConfig       `json:"smtp"`
	AutoForward     bool             `json:"auto_forward"`
	RetentionDays   int              `json:"retention_days"`
	RealIPHeader    string           `json:"real_ip_header"`
	CustomTemplates []CustomTemplate `json:"custom_templates"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
}

type Store struct {
	mu   sync.RWMutex
	path string
	st   State
}

func loadStore(path string) (*Store, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("cannot parse state: %w", err)
	}
	if st.AdminUser == "" {
		st.AdminUser = "admin"
	}
	if st.SMTP.Port == 0 {
		st.SMTP.Port = 587
	}
	if st.SMTP.Auth == "" {
		st.SMTP.Auth = "plain"
	}
	if st.Schema < 2 {
		st.Schema = 2
		st.AutoForward = true
	}
	if st.RetentionDays <= 0 {
		st.RetentionDays = 30
	}
	if st.RealIPHeader == "" {
		st.RealIPHeader = "auto"
	}
	if st.Schema < 4 {
		st.Schema = 4
	}
	return &Store{path: path, st: st}, nil
}

func initStore(path, password, user string) error {
	if _, err := os.Stat(path); err == nil {
		return errors.New("state file already exists")
	}
	if password == "" {
		password = randomToken(20)
	}
	if user == "" {
		user = "admin"
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	now := time.Now()
	st := State{
		Schema:        4,
		AdminUser:     user,
		PasswordHash:  hashPassword(password),
		WebhookToken:  randomToken(32),
		SMTP:          SMTPConfig{Port: 587, Auth: "plain"},
		AutoForward:   true,
		RetentionDays: 30,
		RealIPHeader:  "auto",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Store) snapshot() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.st
}

func (s *Store) update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.st
	st := s.st
	if err := fn(&st); err != nil {
		return err
	}
	st.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		s.st = old
		return err
	}
	if err := os.Chmod(tmp, 0600); err != nil {
		s.st = old
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		s.st = old
		return err
	}
	s.st = st
	return nil
}

type session struct {
	Expiry time.Time
	CSRF   string
}

type App struct {
	store    *Store
	msgs     *MessageStore
	sessions map[string]*session
	sessMu   sync.Mutex
	jobs     chan mailJob
	ipQueue  chan ipJob
	errMu    sync.RWMutex
	lastErr  string
	errAt    time.Time
	ipDbgMu  sync.RWMutex
	ipDbg    ipDebugInfo
}

type mailJob struct {
	MessageID int64
	Subject   string
	Body      string
	CreatedAt time.Time
}

func newApp(store *Store, msgs *MessageStore) *App {
	return &App{
		store:    store,
		msgs:     msgs,
		sessions: make(map[string]*session),
		jobs:     make(chan mailJob, queueSize),
		ipQueue:  make(chan ipJob, queueSize),
	}
}

func portableDataDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "data"
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), "data")
}

func main() {
	var (
		addr          = flag.String("addr", "0.0.0.0:8000", "listen address")
		statePath     = flag.String("state", "", "state file path (default: <binary>/data/state.json)")
		dbPath        = flag.String("db", "", "SQLite message database path (default: <binary>/data/messages.db)")
		initMode      = flag.Bool("init", false, "initialize state file and exit")
		passwordStdin = flag.Bool("password-stdin", false, "read initial password from stdin")
		adminUser     = flag.String("user", "admin", "initial admin username")
	)
	flag.Parse()

	stateExplicit, dbExplicit := false, false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "state":
			stateExplicit = true
		case "db":
			dbExplicit = true
		}
	})
	dataDir := portableDataDir()
	if !stateExplicit || strings.TrimSpace(*statePath) == "" {
		*statePath = filepath.Join(dataDir, "state.json")
		stateExplicit = false
	}
	if !dbExplicit || strings.TrimSpace(*dbPath) == "" {
		if stateExplicit {
			*dbPath = filepath.Join(filepath.Dir(*statePath), "messages.db")
		} else {
			*dbPath = filepath.Join(dataDir, "messages.db")
		}
	}

	if *initMode {
		password := ""
		if *passwordStdin {
			sc := bufio.NewScanner(os.Stdin)
			if sc.Scan() {
				password = strings.TrimSpace(sc.Text())
			}
			if err := sc.Err(); err != nil {
				log.Fatalf("read password: %v", err)
			}
		}
		if err := initStore(*statePath, password, *adminUser); err != nil {
			log.Fatalf("init: %v", err)
		}
		st, err := loadStore(*statePath)
		if err != nil {
			log.Fatalf("load state: %v", err)
		}
		fmt.Printf("initialized %s\nwebhook token: %s\n", *statePath, st.snapshot().WebhookToken)
		return
	}

	if _, err := os.Stat(*statePath); os.IsNotExist(err) {
		if stateExplicit {
			log.Fatalf("state file %s not found; run `notifyhub-lite -init -state %s -password-stdin` first", *statePath, *statePath)
		}
		password := randomToken(20)
		if err := initStore(*statePath, password, *adminUser); err != nil {
			log.Fatalf("initialize state: %v", err)
		}
		passwordFile := filepath.Join(filepath.Dir(*statePath), "admin_password.txt")
		if err := os.WriteFile(passwordFile, []byte(password+"\n"), 0600); err != nil {
			log.Printf("warning: cannot write password file: %v", err)
		}
		st, err := loadStore(*statePath)
		if err != nil {
			log.Fatalf("load state: %v", err)
		}
		fmt.Printf("\nNotifyHub Lite 首次启动\n")
		fmt.Printf("  数据目录: %s\n", filepath.Dir(*statePath))
		fmt.Printf("  管理员账号: %s\n", st.snapshot().AdminUser)
		fmt.Printf("  管理员密码: %s\n", password)
		fmt.Printf("  密码文件: %s\n", passwordFile)
		fmt.Printf("  Webhook Token: %s\n", st.snapshot().WebhookToken)
		displayAddr := strings.Replace(*addr, "0.0.0.0", "<服务器IP>", 1)
		displayAddr = strings.Replace(displayAddr, "[::]", "<服务器IP>", 1)
		fmt.Printf("  访问地址: http://%s\n\n", displayAddr)
	} else if err != nil {
		log.Fatalf("check state: %v", err)
	}
	store, err := loadStore(*statePath)
	if err != nil {
		log.Fatalf("load state: %v", err)
	}

	msgs, err := openMessages(*dbPath)
	if err != nil {
		log.Fatalf("open message database: %v", err)
	}
	defer msgs.Close()

	app := newApp(store, msgs)
	app.cleanup()
	go app.cleanupLoop()
	go app.worker()
	for i := 0; i < 2; i++ {
		go app.ipWorker()
	}
	go app.backfillIP()

	web, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("embedded web files: %v", err)
	}
	staticFS, err := fs.Sub(web, "static")
	if err != nil {
		log.Fatalf("embedded static files: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "notifyhub-lite", "time": time.Now().UTC()})
	})
	mux.HandleFunc("/login", app.handleLoginPage)
	mux.HandleFunc("/api/login", app.handleLogin)
	mux.HandleFunc("/api/logout", app.handleLogout)
	mux.HandleFunc("/api/state", app.withAuth(app.handleState))
	mux.HandleFunc("/api/messages", app.withAuth(app.handleMessages))
	mux.HandleFunc("/api/messages/", app.withAuth(app.handleMessages))
	mux.HandleFunc("/api/settings", app.withAuth(app.handleSettings))
	mux.HandleFunc("/api/templates", app.withAuth(app.handleTemplates))
	mux.HandleFunc("/api/templates/", app.withAuth(app.handleTemplates))
	mux.HandleFunc("/api/password", app.withAuth(app.handlePassword))
	mux.HandleFunc("/api/test-mail", app.withAuth(app.handleTestMail))
	mux.HandleFunc("/hook/", app.handleHook)
	mux.HandleFunc("/webhook/", app.handleHook)
	mux.HandleFunc("/hook", app.handleHook)
	mux.HandleFunc("/webhook", app.handleHook)
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
	mux.HandleFunc("/", app.handleIndex)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           securityHeaders(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	log.Printf("notifyhub-lite listening on %s", *addr)
	log.Fatal(srv.ListenAndServe())
}

func (a *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if _, ok := a.getSession(r); !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	a.serveHTML(w, "app.html")
}

func (a *App) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.getSession(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a.serveHTML(w, "login.html")
}

func (a *App) serveHTML(w http.ResponseWriter, name string) {
	data, err := webFS.ReadFile("web/" + name)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (a *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "JSON required"})
		return
	}
	var req loginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	st := a.store.snapshot()
	if !strings.EqualFold(strings.TrimSpace(req.Username), st.AdminUser) || !verifyPassword(req.Password, st.PasswordHash) {
		time.Sleep(400 * time.Millisecond)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "用户名或密码错误"})
		return
	}
	token, sess := a.newSession()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "csrf": sess.CSRF})
}

func (a *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	sess, ok := a.getSession(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "未登录"})
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF")), []byte(sess.CSRF)) != 1 {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "CSRF 校验失败"})
		return
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.sessMu.Lock()
		delete(a.sessions, c.Value)
		a.sessMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleState(w http.ResponseWriter, r *http.Request, sess *session) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	st := a.store.snapshot()
	stats, err := a.msgs.Stats()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取消息统计失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"username":      st.AdminUser,
		"webhook_token": st.WebhookToken,
		"smtp": map[string]any{
			"host":         st.SMTP.Host,
			"port":         st.SMTP.Port,
			"username":     st.SMTP.Username,
			"from":         st.SMTP.From,
			"to":           st.SMTP.To,
			"auth":         st.SMTP.Auth,
			"password_set": st.SMTP.Password != "",
		},
		"settings": map[string]any{
			"auto_forward":   st.AutoForward,
			"retention_days": st.RetentionDays,
			"real_ip_header": st.RealIPHeader,
		},
		"templates":     templatesView(st.CustomTemplates),
		"ip_debug":      a.ipDebugSnapshot(),
		"stats":         stats,
		"last_error":    a.getLastError(),
		"last_error_at": a.getLastErrorAt(),
		"csrf":          sess.CSRF,
	})
}

type settingsRequest struct {
	SMTP          SMTPConfig `json:"smtp"`
	WebhookToken  string     `json:"webhook_token"`
	AutoForward   *bool      `json:"auto_forward"`
	RetentionDays *int       `json:"retention_days"`
	RealIPHeader  string     `json:"real_ip_header"`
}

func (a *App) handleSettings(w http.ResponseWriter, r *http.Request, sess *session) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req settingsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	req.WebhookToken = strings.TrimSpace(req.WebhookToken)
	if !tokenPattern.MatchString(req.WebhookToken) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Token 需为 8-64 位字母、数字、下划线或短横线"})
		return
	}
	req.RealIPHeader = strings.TrimSpace(req.RealIPHeader)
	if req.RealIPHeader == "" || strings.EqualFold(req.RealIPHeader, "auto") {
		req.RealIPHeader = "auto"
	} else if !headerPattern.MatchString(req.RealIPHeader) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "真实 IP 请求头名称不合法"})
		return
	}
	req.SMTP.Host = strings.TrimSpace(req.SMTP.Host)
	req.SMTP.Username = strings.TrimSpace(req.SMTP.Username)
	req.SMTP.From = strings.TrimSpace(req.SMTP.From)
	req.SMTP.To = strings.TrimSpace(req.SMTP.To)
	req.SMTP.Auth = strings.ToLower(strings.TrimSpace(req.SMTP.Auth))
	if req.SMTP.Host == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "SMTP 服务器不能为空"})
		return
	}
	if req.SMTP.Port == 0 {
		req.SMTP.Port = 587
	}
	if req.SMTP.Port < 1 || req.SMTP.Port > 65535 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "SMTP 端口无效"})
		return
	}
	if req.SMTP.Auth != "plain" && req.SMTP.Auth != "login" && req.SMTP.Auth != "none" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "认证方式无效"})
		return
	}
	if req.SMTP.Username == "" {
		req.SMTP.Auth = "none"
	}
	if _, err := mail.ParseAddress(req.SMTP.From); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "发件邮箱格式不正确"})
		return
	}
	if _, err := parseRecipients(req.SMTP.To); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "收件邮箱格式不正确"})
		return
	}

	days := 30
	if req.RetentionDays != nil {
		days = *req.RetentionDays
	}
	if days < 1 || days > 3650 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "保留天数需在 1-3650 之间"})
		return
	}
	err := a.store.update(func(st *State) error {
		oldPW := st.SMTP.Password
		st.SMTP = req.SMTP
		if req.SMTP.Password == "" {
			st.SMTP.Password = oldPW
		}
		st.WebhookToken = req.WebhookToken
		if req.AutoForward != nil {
			st.AutoForward = *req.AutoForward
		}
		st.RetentionDays = days
		st.RealIPHeader = req.RealIPHeader
		st.Schema = 4
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存失败: " + err.Error()})
		return
	}
	a.cleanup()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type passwordRequest struct {
	Old string `json:"old_password"`
	New string `json:"new_password"`
}

func (a *App) handlePassword(w http.ResponseWriter, r *http.Request, sess *session) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req passwordRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	st := a.store.snapshot()
	if !verifyPassword(req.Old, st.PasswordHash) {
		time.Sleep(300 * time.Millisecond)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "当前密码不正确"})
		return
	}
	if len([]rune(req.New)) < 8 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "新密码至少 8 位"})
		return
	}
	if err := a.store.update(func(s *State) error {
		s.PasswordHash = hashPassword(req.New)
		return nil
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存失败"})
		return
	}
	// Password changes invalidate every existing session, including this one.
	a.sessMu.Lock()
	a.sessions = make(map[string]*session)
	a.sessMu.Unlock()
	nTok, nSess := a.newSession()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    nTok,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "csrf": nSess.CSRF})
}

func (a *App) handleTestMail(w http.ResponseWriter, r *http.Request, _ *session) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	cfg := a.store.snapshot().SMTP
	if cfg.Host == "" || cfg.To == "" || cfg.From == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请先保存完整的 SMTP 配置"})
		return
	}
	subject := "NotifyHub Lite 测试邮件"
	body := "这是一封测试邮件。\n\n如果你看到它，说明 Webhook 到 SMTP 的链路已经通了。\n发送时间：" + time.Now().Format("2006-01-02 15:04:05")
	if err := sendMail(cfg, subject, body); err != nil {
		a.setLastError(err.Error())
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	a.setLastError("")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleHook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
		return
	}
	token := ""
	switch {
	case strings.HasPrefix(r.URL.Path, "/hook/"):
		token = strings.TrimPrefix(r.URL.Path, "/hook/")
	case strings.HasPrefix(r.URL.Path, "/webhook/"):
		token = strings.TrimPrefix(r.URL.Path, "/webhook/")
	default:
		token = r.URL.Query().Get("token")
	}
	token = strings.TrimSpace(token)
	st := a.store.snapshot()
	if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(st.WebhookToken)) != 1 {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "payload too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot read body"})
		return
	}

	headerSubject := firstNonEmpty(r.Header.Get("X-Notify-Subject"), r.Header.Get("X-Notify-Title"))
	formatted := formatPayload(r.Header.Get("Content-Type"), body, headerSubject, r.Header.Get("X-Notify-Forward"), r.Header.Get("X-GitHub-Event"), st.CustomTemplates)
	smtpReady := st.SMTP.Host != "" && st.SMTP.To != "" && st.SMTP.From != ""
	shouldForward := st.AutoForward
	if formatted.Forward != nil {
		shouldForward = *formatted.Forward
	}

	status := "skipped"
	errMsg := ""
	if shouldForward {
		status = "pending"
		if !smtpReady {
			errMsg = "SMTP 未配置，消息已保存，配置后可手动转发"
		}
	}

	sourceIP, matchedHeader := a.clientIP(r, st.RealIPHeader)
	a.recordIPDebug(r, sourceIP, matchedHeader, st.RealIPHeader)
	msg := &Message{
		ReceivedAt:   nowString(),
		Token:        token,
		SourceIP:     sourceIP,
		Subject:      formatted.Subject,
		Body:         formatted.Body,
		RawBody:      string(body),
		ContentType:  strings.TrimSpace(r.Header.Get("Content-Type")),
		TemplateName: formatted.TemplateName,
		Status:       status,
		Forward:      shouldForward,
		EmailTo:      st.SMTP.To,
		Error:        errMsg,
	}
	id, err := a.msgs.Insert(msg)
	if err != nil {
		log.Printf("store webhook message: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存消息失败"})
		return
	}
	a.enqueueIP(id, msg.SourceIP)
	if shouldForward && smtpReady {
		job := mailJob{MessageID: id, Subject: formatted.Subject, Body: formatted.Body, CreatedAt: time.Now()}
		select {
		case a.jobs <- job:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "stored": true, "queued": true})
			return
		default:
			_ = a.msgs.SetStatus(id, "failed", "发送队列已满，请手动重试")
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "queue full", "id": id, "stored": true})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "stored": true, "queued": false, "forwarded": false})
}

func (a *App) worker() {
	for job := range a.jobs {
		msg, err := a.msgs.Get(job.MessageID)
		if err != nil {
			log.Printf("delivery skipped: message %d not found: %v", job.MessageID, err)
			continue
		}
		if msg.Status != "pending" {
			log.Printf("delivery skipped: message %d status=%s", job.MessageID, msg.Status)
			continue
		}
		cfg := a.store.snapshot().SMTP
		if err := sendMail(cfg, job.Subject, job.Body); err != nil {
			_ = a.msgs.SetStatus(job.MessageID, "failed", err.Error())
			a.setLastError(err.Error())
			log.Printf("delivery failed: %v", err)
			continue
		}
		_ = a.msgs.SetStatus(job.MessageID, "forwarded", "")
		a.setLastError("")
		log.Printf("delivery sent: %s", job.Subject)
	}
}

func (a *App) cleanup() {
	st := a.store.snapshot()
	n, err := a.msgs.Cleanup(st.RetentionDays)
	if err != nil {
		log.Printf("cleanup messages: %v", err)
		return
	}
	if n > 0 {
		log.Printf("cleanup messages: removed %d older than %d days", n, st.RetentionDays)
	}
}

func (a *App) cleanupLoop() {
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for range ticker.C {
		a.cleanup()
	}
}

func (a *App) withAuth(fn func(http.ResponseWriter, *http.Request, *session)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := a.getSession(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "未登录"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF")), []byte(sess.CSRF)) != 1 {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "CSRF 校验失败"})
				return
			}
		}
		fn(w, r, sess)
	}
}

func (a *App) newSession() (string, *session) {
	tok := randomToken(32)
	s := &session{Expiry: time.Now().Add(sessionTTL), CSRF: randomToken(24)}
	a.sessMu.Lock()
	a.sessions[tok] = s
	a.sessMu.Unlock()
	return tok, s
}

func (a *App) getSession(r *http.Request) (*session, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil, false
	}
	a.sessMu.Lock()
	defer a.sessMu.Unlock()
	s, ok := a.sessions[c.Value]
	if !ok {
		return nil, false
	}
	if time.Now().After(s.Expiry) {
		delete(a.sessions, c.Value)
		return nil, false
	}
	return s, true
}

func (a *App) setLastError(msg string) {
	a.errMu.Lock()
	a.lastErr = msg
	a.errAt = time.Now()
	a.errMu.Unlock()
}

func (a *App) getLastError() string {
	a.errMu.RLock()
	defer a.errMu.RUnlock()
	return a.lastErr
}

func (a *App) getLastErrorAt() string {
	a.errMu.RLock()
	defer a.errMu.RUnlock()
	if a.errAt.IsZero() {
		return ""
	}
	return a.errAt.Format(time.RFC3339)
}

type formattedPayload struct {
	Subject      string
	Body         string
	TemplateID   string
	TemplateName string
	Forward      *bool
}

var payloadLabels = map[string]string{
	"subject": "标题", "title": "标题", "alert": "标题", "name": "标题", "event": "事件", "summary": "摘要",
	"message": "内容", "description": "内容", "detail": "详情", "details": "详情", "text": "文本",
	"content": "内容", "body": "内容", "msg": "内容",
	"level": "级别", "severity": "级别", "priority": "优先级",
	"status": "状态", "state": "状态",
	"host": "主机", "hostname": "主机", "server": "服务器", "instance": "实例", "device": "设备", "node": "节点",
	"service": "服务", "app": "应用", "application": "应用", "component": "组件", "job": "任务",
	"time": "时间", "timestamp": "时间", "date": "日期", "created_at": "创建时间", "occurred_at": "发生时间",
	"url": "链接", "link": "链接", "href": "链接",
	"ip": "地址", "address": "地址", "source": "来源", "env": "环境", "environment": "环境",
}

var payloadOrder = []string{
	"subject", "title", "alert", "name", "event", "summary",
	"message", "description", "detail", "details", "text", "content", "body", "msg",
	"level", "severity", "priority", "status", "state",
	"host", "hostname", "server", "instance", "device", "node",
	"service", "app", "application", "component", "job",
	"time", "timestamp", "date", "created_at", "occurred_at",
	"url", "link", "href", "ip", "address", "source", "env", "environment",
}

func formatPayload(contentType string, body []byte, headerSubject, headerForward, githubEvent string, custom []CustomTemplate) formattedPayload {
	text := strings.TrimSpace(string(body))
	subject := strings.TrimSpace(headerSubject)
	templateID := ""
	templateName := ""
	var forward *bool
	if v := strings.TrimSpace(headerForward); v != "" {
		b := strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
		forward = boolPtr(b)
	}

	lowerCT := strings.ToLower(contentType)
	isJSON := strings.Contains(lowerCT, "json") || strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")
	if isJSON {
		var v any
		if err := json.Unmarshal(body, &v); err == nil {
			if m, ok := v.(map[string]any); ok {
				if b := parseForward(m["forward"]); b != nil {
					forward = b
				}
				result := renderTemplatedPayload(m, custom, githubEvent)
				templateID = result.ID
				templateName = result.Name
				if subject == "" {
					subject = result.Subject
				}
				text = result.Body
				if strings.TrimSpace(text) == "" {
					text = renderPayloadMap(m)
				}
			} else {
				templateID = "generic"
				templateName = "通用 JSON"
				text = renderJSONValue(v, 0)
			}
		}
	} else if strings.Contains(lowerCT, "application/x-www-form-urlencoded") {
		if vals, err := url.ParseQuery(string(body)); err == nil {
			m := make(map[string]any, len(vals))
			for k, vv := range vals {
				if len(vv) == 1 {
					m[k] = vv[0]
				} else {
					m[k] = vv
				}
			}
			if b := parseForward(m["forward"]); b != nil {
				forward = b
			}
			result := renderTemplatedPayload(m, custom, "")
			templateID = result.ID
			templateName = result.Name
			if subject == "" {
				subject = result.Subject
			}
			text = result.Body
			if strings.TrimSpace(text) == "" {
				text = renderPayloadMap(m)
			}
		}
	}
	if text == "" {
		text = "(空消息)"
	}
	if subject == "" {
		subject = "Webhook 通知"
		first := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
		if first != "" {
			subject = truncateRunes(strings.TrimSuffix(first, "。"), 80)
		}
	}
	return formattedPayload{Subject: truncateRunes(subject, 150), Body: text, TemplateID: templateID, TemplateName: templateName, Forward: forward}
}

func boolPtr(b bool) *bool {
	return &b
}

func parseForward(v any) *bool {
	switch val := v.(type) {
	case bool:
		return boolPtr(val)
	case string:
		s := strings.ToLower(strings.TrimSpace(val))
		if s == "true" || s == "1" || s == "yes" || s == "on" {
			return boolPtr(true)
		}
		if s == "false" || s == "0" || s == "no" || s == "off" {
			return boolPtr(false)
		}
	}
	return nil
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func renderPayloadMap(m map[string]any) string {
	var b strings.Builder
	seen := make(map[string]bool, len(m))
	for _, key := range payloadOrder {
		if seen[key] {
			continue
		}
		v, ok := m[key]
		if !ok || key == "forward" {
			continue
		}
		seen[key] = true
		writeField(&b, payloadLabels[key], v, 0)
	}
	var rest []string
	for k := range m {
		if k == "forward" || seen[k] {
			continue
		}
		rest = append(rest, k)
	}
	sort.Strings(rest)
	for _, k := range rest {
		writeField(&b, k, m[k], 0)
	}
	return strings.TrimSpace(b.String())
}

func readableValue(label, s string) string {
	if s == "" {
		return s
	}
	switch label {
	case "级别", "状态", "优先级":
		switch strings.ToLower(s) {
		case "info", "information":
			return "信息"
		case "warning", "warn":
			return "警告"
		case "error":
			return "错误"
		case "critical", "fatal":
			return "严重"
		case "debug":
			return "调试"
		case "ok", "success", "healthy", "up":
			return "正常"
		case "failed", "failure":
			return "失败"
		case "down":
			return "故障"
		case "firing":
			return "告警中"
		case "pending":
			return "等待处理"
		case "resolved", "recovered":
			return "已恢复"
		}
	case "时间", "创建时间", "发生时间":
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, s); err == nil {
				return t.Local().Format("2006-01-02 15:04:05")
			}
		}
	}
	return s
}

func writeField(b *strings.Builder, label string, v any, indent int) {
	pad := strings.Repeat("  ", indent)
	switch val := v.(type) {
	case nil:
		fmt.Fprintf(b, "%s%s：空\n", pad, label)
	case string:
		trimmed := readableValue(label, strings.TrimSpace(val))
		if trimmed == "" {
			fmt.Fprintf(b, "%s%s：空\n", pad, label)
		} else if strings.Contains(trimmed, "\n") {
			fmt.Fprintf(b, "%s%s：\n", pad, label)
			for _, line := range strings.Split(trimmed, "\n") {
				fmt.Fprintf(b, "%s  %s\n", pad, line)
			}
		} else {
			fmt.Fprintf(b, "%s%s：%s\n", pad, label, trimmed)
		}
	case bool:
		word := "否"
		if val {
			word = "是"
		}
		fmt.Fprintf(b, "%s%s：%s\n", pad, label, word)
	case []any:
		if len(val) == 0 {
			fmt.Fprintf(b, "%s%s：空\n", pad, label)
			return
		}
		fmt.Fprintf(b, "%s%s：\n", pad, label)
		for _, item := range val {
			if isScalar(item) {
				fmt.Fprintf(b, "%s  - %s\n", pad, scalarString(item))
				continue
			}
			fmt.Fprintf(b, "%s  - %s\n", pad, inlineValue(item))
		}
	case map[string]any:
		if len(val) == 0 {
			fmt.Fprintf(b, "%s%s：空\n", pad, label)
			return
		}
		fmt.Fprintf(b, "%s%s：\n", pad, label)
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			child := k
			if cn, ok := payloadLabels[k]; ok {
				child = cn
			}
			writeField(b, child, val[k], indent+1)
		}
	default:
		fmt.Fprintf(b, "%s%s：%s\n", pad, label, scalarString(val))
	}
}

func renderJSONValue(v any, indent int) string {
	if isScalar(v) {
		return scalarString(v)
	}
	var b strings.Builder
	writeField(&b, "数据", v, indent)
	return strings.TrimSpace(b.String())
}

func isScalar(v any) bool {
	switch v.(type) {
	case string, float64, bool, nil:
		return true
	default:
		return false
	}
}

func scalarString(v any) string {
	switch val := v.(type) {
	case nil:
		return "空"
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
		return fmt.Sprint(val)
	}
}

func inlineValue(v any) string {
	switch val := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+inlineValue(val[k]))
		}
		return strings.Join(parts, "，")
	case []any:
		parts := make([]string, 0, len(val))
		for _, item := range val {
			parts = append(parts, inlineValue(item))
		}
		return strings.Join(parts, "，")
	default:
		return scalarString(v)
	}
}

func sendMail(cfg SMTPConfig, subject, body string) error {
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		return errors.New("SMTP 服务器为空")
	}
	port := cfg.Port
	if port == 0 {
		port = 587
	}
	from, err := mail.ParseAddress(strings.TrimSpace(cfg.From))
	if err != nil {
		return fmt.Errorf("发件邮箱无效: %w", err)
	}
	to, err := parseRecipients(cfg.To)
	if err != nil {
		return err
	}
	authMethod := strings.ToLower(strings.TrimSpace(cfg.Auth))
	if authMethod == "" {
		authMethod = "plain"
	}
	if cfg.Username == "" {
		authMethod = "none"
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return fmt.Errorf("连接 SMTP 失败: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(45 * time.Second))
	implicitTLS := port == 465
	tlsActive := implicitTLS
	if implicitTLS {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
		if err := tlsConn.Handshake(); err != nil {
			_ = conn.Close()
			return fmt.Errorf("SMTP TLS 握手失败: %w", err)
		}
		conn = tlsConn
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("SMTP 握手失败: %w", err)
	}
	defer c.Close()

	if !implicitTLS {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
				return fmt.Errorf("SMTP STARTTLS 失败: %w", err)
			}
			tlsActive = true
		}
	}

	if authMethod != "none" && !tlsActive && !isLocalSMTP(host) {
		return errors.New("SMTP 连接未加密，已拒绝发送密码；请使用 465 端口或 STARTTLS，或把认证方式改为无认证")
	}

	if authMethod != "none" {
		var auth smtp.Auth
		if authMethod == "login" {
			auth = &loginAuth{username: cfg.Username, password: cfg.Password}
		} else {
			auth = smtp.PlainAuth("", cfg.Username, cfg.Password, host)
		}
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("SMTP 认证失败: %w", err)
		}
	}

	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("SMTP MAIL FROM 失败: %w", err)
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt.Address); err != nil {
			return fmt.Errorf("SMTP RCPT TO 失败: %w", err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA 失败: %w", err)
	}
	if _, err := w.Write(buildEmail(from, to, subject, body)); err != nil {
		_ = w.Close()
		return fmt.Errorf("写入邮件失败: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("发送邮件失败: %w", err)
	}
	if err := c.Quit(); err != nil {
		return fmt.Errorf("SMTP QUIT 失败: %w", err)
	}
	return nil
}

type loginAuth struct {
	username string
	password string
}

func isLocalSMTP(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func (a *loginAuth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", []byte(a.username), nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	if strings.Contains(strings.ToLower(string(fromServer)), "password") {
		return []byte(a.password), nil
	}
	return []byte(a.username), nil
}

func buildEmail(from *mail.Address, to []*mail.Address, subject, body string) []byte {
	toHeader := make([]string, 0, len(to))
	for _, a := range to {
		toHeader = append(toHeader, a.String())
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.ReplaceAll(body, "\n", "\r\n")
	headers := []string{
		"From: " + from.String(),
		"To: " + strings.Join(toHeader, ", "),
		"Subject: " + mime.BEncoding.Encode("UTF-8", sanitizeHeader(subject)),
		"Date: " + time.Now().Format(time.RFC1123Z),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=UTF-8",
		"Content-Transfer-Encoding: 8bit",
	}
	return []byte(strings.Join(headers, "\r\n") + "\r\n\r\n" + body + "\r\n")
}

func parseRecipients(v string) ([]*mail.Address, error) {
	v = strings.ReplaceAll(v, ";", ",")
	parts := strings.Split(v, ",")
	out := make([]*mail.Address, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		a, err := mail.ParseAddress(p)
		if err != nil {
			return nil, fmt.Errorf("收件邮箱无效: %s", p)
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, errors.New("收件邮箱为空")
	}
	return out, nil
}

func hashPassword(password string) string {
	salt := randomBytes(16)
	key := pbkdf2([]byte(password), salt, 120000, 32)
	return fmt.Sprintf("pbkdf2$120000$%s$%s", b64(salt), b64(key))
}

func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 10000 || iter > 1000000 {
		return false
	}
	salt, err := unb64(parts[2])
	if err != nil {
		return false
	}
	want, err := unb64(parts[3])
	if err != nil {
		return false
	}
	got := pbkdf2([]byte(password), salt, iter, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func pbkdf2(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	blocks := (keyLen + hashLen - 1) / hashLen
	dk := make([]byte, 0, blocks*hashLen)
	var buf [4]byte
	for block := 1; block <= blocks; block++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(buf[:], uint32(block))
		prf.Write(buf[:])
		u := prf.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for n := 1; n < iter; n++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(nil)
			for i := range t {
				t[i] ^= u[i]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func randomToken(n int) string {
	return hex.EncodeToString(randomBytes((n + 1) / 2))[:n]
}

func b64(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func unb64(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(s)
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func sanitizeHeader(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}

func truncateRunes(s string, n int) string {
	rs := []rune(s)
	if len(rs) <= n {
		return s
	}
	return string(rs[:n]) + "…"
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}
