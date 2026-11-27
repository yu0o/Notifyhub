package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Message struct {
	ID           int64  `json:"id"`
	ReceivedAt   string `json:"received_at"`
	Token        string `json:"token"`
	SourceIP     string `json:"source_ip"`
	Subject      string `json:"subject"`
	Body         string `json:"body"`
	RawBody      string `json:"raw_body,omitempty"`
	ContentType  string `json:"content_type"`
	TemplateName string `json:"template_name"`
	Status       string `json:"status"`
	Forward      bool   `json:"forward"`
	EmailTo      string `json:"email_to"`
	Error        string `json:"error"`
	ForwardedAt  string `json:"forwarded_at"`
	IPLocation   string `json:"ip_location"`
	IPISP        string `json:"ip_isp"`
	IPResolvedAt string `json:"ip_resolved_at"`
	IPError      string `json:"ip_error"`
}

type IPCache struct {
	IP         string `json:"ip"`
	Location   string `json:"location"`
	ISP        string `json:"isp"`
	ResolvedAt string `json:"resolved_at"`
	Error      string `json:"error"`
}

type DBStats struct {
	Total     int64 `json:"total"`
	Today     int64 `json:"today"`
	Pending   int64 `json:"pending"`
	Forwarded int64 `json:"forwarded"`
	Failed    int64 `json:"failed"`
	Skipped   int64 `json:"skipped"`
}

type MessageStore struct {
	db *sql.DB
}

func openMessages(path string) (*MessageStore, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA busy_timeout=5000",
		"PRAGMA foreign_keys=ON",
	} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	schema := `
CREATE TABLE IF NOT EXISTS messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  received_at TEXT NOT NULL,
  token TEXT NOT NULL DEFAULT '',
  source_ip TEXT NOT NULL DEFAULT '',
  subject TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  raw_body TEXT NOT NULL DEFAULT '',
  content_type TEXT NOT NULL DEFAULT '',
  template_name TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending',
  forward INTEGER NOT NULL DEFAULT 1,
  email_to TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  forwarded_at TEXT,
  created_at TEXT NOT NULL,
  ip_location TEXT NOT NULL DEFAULT '',
  ip_isp TEXT NOT NULL DEFAULT '',
  ip_resolved_at TEXT NOT NULL DEFAULT '',
  ip_error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_messages_received ON messages(received_at DESC);
CREATE INDEX IF NOT EXISTS idx_messages_status ON messages(status);
CREATE TABLE IF NOT EXISTS ip_cache (
  ip TEXT PRIMARY KEY,
  location TEXT NOT NULL DEFAULT '',
  isp TEXT NOT NULL DEFAULT '',
  resolved_at TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT ''
);
`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	for _, col := range []struct{ name, def string }{
		{"ip_location", "TEXT NOT NULL DEFAULT ''"},
		{"ip_isp", "TEXT NOT NULL DEFAULT ''"},
		{"ip_resolved_at", "TEXT NOT NULL DEFAULT ''"},
		{"ip_error", "TEXT NOT NULL DEFAULT ''"},
		{"template_name", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(db, "messages", col.name, col.def); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if path != ":memory:" {
		for _, file := range []string{path, path + "-wal", path + "-shm"} {
			_ = os.Chmod(file, 0600)
		}
	}
	return &MessageStore{db: db}, nil
}

func (m *MessageStore) Close() error {
	return m.db.Close()
}

func nowString() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func (m *MessageStore) Insert(msg *Message) (int64, error) {
	res, err := m.db.Exec(`
INSERT INTO messages
(received_at, token, source_ip, subject, body, raw_body, content_type, template_name, status, forward, email_to, error, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.ReceivedAt, msg.Token, msg.SourceIP, msg.Subject, msg.Body, msg.RawBody, msg.ContentType, msg.TemplateName,
		msg.Status, boolInt(msg.Forward), msg.EmailTo, msg.Error, msg.ReceivedAt,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (m *MessageStore) Get(id int64) (*Message, error) {
	row := m.db.QueryRow(`SELECT id,received_at,token,source_ip,subject,body,raw_body,content_type,COALESCE(template_name,''),status,forward,email_to,error,COALESCE(forwarded_at,''),COALESCE(ip_location,''),COALESCE(ip_isp,''),COALESCE(ip_resolved_at,''),COALESCE(ip_error,'')
FROM messages WHERE id=?`, id)
	return scanMessage(row)
}

func (m *MessageStore) List(limit, offset int, status, query string) ([]Message, int, error) {
	where, args := buildWhere(status, query)
	var total int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM messages `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, offset)
	rows, err := m.db.Query(`SELECT id,received_at,token,source_ip,subject,body,raw_body,content_type,COALESCE(template_name,''),status,forward,email_to,error,COALESCE(forwarded_at,''),COALESCE(ip_location,''),COALESCE(ip_isp,''),COALESCE(ip_resolved_at,''),COALESCE(ip_error,'')
FROM messages `+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]Message, 0, limit)
	for rows.Next() {
		msg, err := scanMessage(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *msg)
	}
	return out, total, rows.Err()
}

func buildWhere(status, query string) (string, []any) {
	var clauses []string
	var args []any
	switch status {
	case "pending", "forwarded", "failed", "skipped":
		clauses = append(clauses, "status = ?")
		args = append(args, status)
	}
	query = strings.TrimSpace(query)
	if query != "" {
		clauses = append(clauses, "(subject LIKE ? OR body LIKE ? OR source_ip LIKE ? OR ip_location LIKE ?)")
		like := "%" + query + "%"
		args = append(args, like, like, like, like)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (m *MessageStore) SetStatus(id int64, status, errMsg string) error {
	var forwardedAt any
	if status == "forwarded" {
		forwardedAt = nowString()
	}
	_, err := m.db.Exec(`UPDATE messages SET status=?, error=?, forwarded_at=? WHERE id=?`, status, errMsg, forwardedAt, id)
	return err
}

func (m *MessageStore) ListUnresolvedIP(limit int) ([]Message, error) {
	rows, err := m.db.Query(`SELECT id,source_ip FROM messages WHERE ip_resolved_at='' AND source_ip<>'' ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var msg Message
		if err := rows.Scan(&msg.ID, &msg.SourceIP); err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

func (m *MessageStore) UpdateIP(id int64, location, isp, errMsg string) error {
	_, err := m.db.Exec(`UPDATE messages SET ip_location=?, ip_isp=?, ip_resolved_at=?, ip_error=? WHERE id=?`,
		location, isp, nowString(), errMsg, id)
	return err
}

func (m *MessageStore) GetIPCache(ip string) (*IPCache, error) {
	var c IPCache
	err := m.db.QueryRow(`SELECT ip,COALESCE(location,''),COALESCE(isp,''),COALESCE(resolved_at,''),COALESCE(error,'') FROM ip_cache WHERE ip=?`, ip).
		Scan(&c.IP, &c.Location, &c.ISP, &c.ResolvedAt, &c.Error)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (m *MessageStore) SaveIPCache(c IPCache) error {
	_, err := m.db.Exec(`INSERT INTO ip_cache(ip,location,isp,resolved_at,error) VALUES(?,?,?,?,?)
ON CONFLICT(ip) DO UPDATE SET location=excluded.location, isp=excluded.isp, resolved_at=excluded.resolved_at, error=excluded.error`,
		c.IP, c.Location, c.ISP, c.ResolvedAt, c.Error)
	return err
}

func (m *MessageStore) MarkPending(id int64) error {
	_, err := m.db.Exec(`UPDATE messages SET status='pending', error='', forward=1, forwarded_at=NULL WHERE id=?`, id)
	return err
}

func (m *MessageStore) MarkSkipped(id int64) error {
	_, err := m.db.Exec(`UPDATE messages SET status='skipped', error='', forward=0, forwarded_at=NULL WHERE id=?`, id)
	return err
}

func (m *MessageStore) Delete(id int64) error {
	_, err := m.db.Exec(`DELETE FROM messages WHERE id=?`, id)
	return err
}

func (m *MessageStore) Cleanup(days int) (int64, error) {
	if days < 1 {
		days = 30
	}
	threshold := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour).Format(time.RFC3339Nano)
	res, err := m.db.Exec(`DELETE FROM messages WHERE received_at < ?`, threshold)
	if err != nil {
		return 0, err
	}
	_, _ = m.db.Exec(`DELETE FROM ip_cache WHERE resolved_at < ?`, threshold)
	return res.RowsAffected()
}

func (m *MessageStore) Stats() (DBStats, error) {
	var s DBStats
	err := m.db.QueryRow(`SELECT
COUNT(*),
COALESCE(SUM(CASE WHEN status='pending' THEN 1 ELSE 0 END),0),
COALESCE(SUM(CASE WHEN status='forwarded' THEN 1 ELSE 0 END),0),
COALESCE(SUM(CASE WHEN status='failed' THEN 1 ELSE 0 END),0),
COALESCE(SUM(CASE WHEN status='skipped' THEN 1 ELSE 0 END),0)
FROM messages`).Scan(&s.Total, &s.Pending, &s.Forwarded, &s.Failed, &s.Skipped)
	if err != nil {
		return s, err
	}
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM messages WHERE received_at >= ?`, start.UTC().Format(time.RFC3339Nano)).Scan(&s.Today); err != nil {
		return s, err
	}
	return s, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanMessage(row rowScanner) (*Message, error) {
	var msg Message
	var forward int
	err := row.Scan(&msg.ID, &msg.ReceivedAt, &msg.Token, &msg.SourceIP, &msg.Subject, &msg.Body,
		&msg.RawBody, &msg.ContentType, &msg.TemplateName, &msg.Status, &forward, &msg.EmailTo, &msg.Error, &msg.ForwardedAt,
		&msg.IPLocation, &msg.IPISP, &msg.IPResolvedAt, &msg.IPError)
	if err != nil {
		return nil, err
	}
	msg.Forward = forward == 1
	return &msg, nil
}

func ensureColumn(db *sql.DB, table, name, definition string) error {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var cid int
		var colName, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &colName, &colType, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if colName == name {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	if found {
		return nil
	}
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + name + ` ` + definition)
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
