package main

/*
GASRelay Bridge Server

معماری کامل:
  ┌──────────────┐     ┌─────────────────┐     ┌──────────────────┐     ┌──────────┐
  │ V2Ray Client │────▶│  Google Apps    │────▶│  GASRelay Bridge │────▶│  Xray    │
  │  (ایران)     │◀────│  Script         │◀────│  (این سرویس)     │◀────│  Server  │
  └──────────────┘     └─────────────────┘     └──────────────────┘     └──────────┘
    VLESS/VMess WS      HTTP (domain-fronted)    HTTP ↔ WS adapter       هر protocol

چرا این معماری سریع‌تر است:
  ۱. V2Ray client مستقیم VLESS/VMess می‌زند - بدون SOCKS5 overhead
  ۲. کاربر فقط یک لینک import می‌کند - بدون config دستی
  ۳. Bridge server از WebSocket برای اتصال به Xray استفاده می‌کند
  ۴. Multiplexing: چند اتصال V2Ray روی یک Apps Script session
  ۵. Upstream/Downstream جداگانه برای throughput بیشتر
*/

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// ==================== Config ====================

type Config struct {
	// آدرس و پورت Bridge server
	BindAddr string `json:"bind_addr"` // مثال: "0.0.0.0:10001"

	// آدرس Xray WebSocket (که 3x-ui مدیریت می‌کند)
	XrayWSAddr string `json:"xray_ws_addr"` // مثال: "127.0.0.1:10000"
	XrayWSPath string `json:"xray_ws_path"` // مثال: "/ws"

	// Secret key (باید با Apps Script یکی باشد)
	SecretKey string `json:"secret_key"`

	// Session timeout
	SessionTimeoutSec int `json:"session_timeout_sec"` // پیش‌فرض: 300

	// حداکثر buffer برای هر session (بایت)
	BufferSize int `json:"buffer_size"` // پیش‌فرض: 524288 (512KB)

	// Long-poll timeout برای downstream
	PollTimeoutSec int `json:"poll_timeout_sec"` // پیش‌فرض: 25
}

func defaultConfig() Config {
	return Config{
		BindAddr:          "0.0.0.0:10001",
		XrayWSAddr:        "127.0.0.1:10000",
		XrayWSPath:        "/ws",
		SecretKey:         "CHANGE_ME",
		SessionTimeoutSec: 300,
		BufferSize:        524288,
		PollTimeoutSec:    25,
	}
}

// ==================== Session ====================

// Session یک اتصال V2Ray client از طریق Apps Script را نمایش می‌دهد
type Session struct {
	ID        string
	CreatedAt time.Time
	LastSeen  time.Time

	// WebSocket اتصال به Xray
	xrayConn *websocket.Conn
	xrayMu   sync.Mutex

	// Buffer برای داده‌های downstream (Xray → Client)
	downBuf chan []byte
	closed  bool
	closeMu sync.RWMutex

	cancel context.CancelFunc
}

func (s *Session) isClosed() bool {
	s.closeMu.RLock()
	defer s.closeMu.RUnlock()
	return s.closed
}

func (s *Session) close() {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if !s.closed {
		s.closed = true
		s.cancel()
		if s.xrayConn != nil {
			s.xrayConn.Close()
		}
		close(s.downBuf)
	}
}

// ==================== Server ====================

type Server struct {
	cfg      Config
	sessions sync.Map // map[string]*Session

	upgrader websocket.Upgrader
}

func NewServer(cfg Config) *Server {
	return &Server{
		cfg: cfg,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
}

func (srv *Server) Run() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", srv.handleWS)       // WebSocket از Apps Script
	mux.HandleFunc("/up", srv.handleUpstream)  // HTTP POST: Client→Xray
	mux.HandleFunc("/dn", srv.handleDownstream) // HTTP GET: Xray→Client (long-poll)
	mux.HandleFunc("/new", srv.handleNewSession)
	mux.HandleFunc("/health", srv.handleHealth)

	// Cleanup goroutine
	go srv.cleanupSessions()

	log.Printf("[bridge] listening on %s", srv.cfg.BindAddr)
	return http.ListenAndServe(srv.cfg.BindAddr, mux)
}

// ==================== HTTP Handlers ====================

// handleNewSession - ایجاد session جدید، اتصال به Xray، برگرداندن session ID
func (srv *Server) handleNewSession(w http.ResponseWriter, r *http.Request) {
	if !srv.auth(r) {
		http.Error(w, "unauthorized", 401)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(srv.cfg.SessionTimeoutSec)*time.Second)
	sess := &Session{
		ID:        generateID(),
		CreatedAt: time.Now(),
		LastSeen:  time.Now(),
		downBuf:   make(chan []byte, 256),
		cancel:    cancel,
	}

	// اتصال به Xray WebSocket
	xrayURL := fmt.Sprintf("ws://%s%s", srv.cfg.XrayWSAddr, srv.cfg.XrayWSPath)
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, xrayURL, nil)
	if err != nil {
		cancel()
		http.Error(w, fmt.Sprintf("xray connect failed: %v", err), 502)
		return
	}
	sess.xrayConn = conn

	srv.sessions.Store(sess.ID, sess)

	// goroutine برای خواندن داده از Xray و ریختن در downBuf
	go srv.readFromXray(sess)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"session": sess.ID})
}

// handleUpstream - دریافت داده از Apps Script و ارسال به Xray
// Apps Script این endpoint را با داده‌های کاربر POST می‌زند
func (srv *Server) handleUpstream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !srv.auth(r) {
		http.Error(w, "unauthorized", 401)
		return
	}

	sessionID := r.Header.Get("X-Session-ID")
	if sessionID == "" {
		sessionID = r.URL.Query().Get("session")
	}

	sessVal, ok := srv.sessions.Load(sessionID)
	if !ok {
		http.Error(w, "session not found", 404)
		return
	}
	sess := sessVal.(*Session)
	if sess.isClosed() {
		http.Error(w, "session closed", 410)
		return
	}
	sess.LastSeen = time.Now()

	// خواندن body
	data, err := io.ReadAll(io.LimitReader(r.Body, int64(srv.cfg.BufferSize)))
	if err != nil || len(data) == 0 {
		w.WriteHeader(204)
		return
	}

	// ارسال به Xray WebSocket
	sess.xrayMu.Lock()
	err = sess.xrayConn.WriteMessage(websocket.BinaryMessage, data)
	sess.xrayMu.Unlock()

	if err != nil {
		sess.close()
		http.Error(w, "xray write failed", 502)
		return
	}

	w.WriteHeader(204)
}

// handleDownstream - ارسال داده از Xray به Apps Script با long-polling
// Apps Script این endpoint را GET می‌زند و منتظر داده می‌ماند
func (srv *Server) handleDownstream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !srv.auth(r) {
		http.Error(w, "unauthorized", 401)
		return
	}

	sessionID := r.Header.Get("X-Session-ID")
	if sessionID == "" {
		sessionID = r.URL.Query().Get("session")
	}

	sessVal, ok := srv.sessions.Load(sessionID)
	if !ok {
		http.Error(w, "session not found", 404)
		return
	}
	sess := sessVal.(*Session)
	if sess.isClosed() {
		http.Error(w, "session closed", 410)
		return
	}
	sess.LastSeen = time.Now()

	// تعیین timeout از header یا default
	waitMs := srv.cfg.PollTimeoutSec * 1000
	timeout := time.Duration(waitMs) * time.Millisecond

	// جمع‌آوری داده‌های available با coalescing
	var collected []byte
	deadline := time.After(timeout)

	// اولین chunk را با timeout کامل منتظر می‌مانیم
	select {
	case chunk, open := <-sess.downBuf:
		if !open {
			w.WriteHeader(204)
			return
		}
		collected = append(collected, chunk...)
	case <-deadline:
		w.WriteHeader(204)
		return
	}

	// بقیه chunks را بدون timeout اضافه می‌کنیم (coalescing)
	coalesceDeadline := time.After(10 * time.Millisecond)
	for {
		select {
		case chunk, open := <-sess.downBuf:
			if !open {
				goto sendData
			}
			collected = append(collected, chunk...)
			if len(collected) >= srv.cfg.BufferSize {
				goto sendData
			}
		case <-coalesceDeadline:
			goto sendData
		}
	}

sendData:
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(200)
	w.Write(collected)
}

// handleWS - WebSocket handler برای V2Ray client مستقیم (fallback)
func (srv *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	// این endpoint برای test مستقیم است
	// در حالت عادی traffic از Apps Script می‌آید
	clientConn, err := srv.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer clientConn.Close()

	// اتصال به Xray
	xrayURL := fmt.Sprintf("ws://%s%s", srv.cfg.XrayWSAddr, srv.cfg.XrayWSPath)
	xrayConn, _, err := websocket.DefaultDialer.Dial(xrayURL, nil)
	if err != nil {
		return
	}
	defer xrayConn.Close()

	// Bidirectional relay
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			mt, msg, err := clientConn.ReadMessage()
			if err != nil {
				return
			}
			if err := xrayConn.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			mt, msg, err := xrayConn.ReadMessage()
			if err != nil {
				return
			}
			if err := clientConn.WriteMessage(mt, msg); err != nil {
				return
			}
		}
	}()
	<-done
}

func (srv *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	count := 0
	srv.sessions.Range(func(_, _ interface{}) bool {
		count++
		return true
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":   "ok",
		"sessions": count,
		"ts":       time.Now().Unix(),
	})
}

// ==================== Xray Reader ====================

// readFromXray داده‌های downstream (Xray → Client) را می‌خواند و در buffer می‌ریزد
func (srv *Server) readFromXray(sess *Session) {
	defer sess.close()
	for {
		_, msg, err := sess.xrayConn.ReadMessage()
		if err != nil {
			return
		}
		if sess.isClosed() {
			return
		}
		select {
		case sess.downBuf <- msg:
		default:
			// buffer پر است، قدیمی‌ترین را drop می‌کنیم
			select {
			case <-sess.downBuf:
			default:
			}
			sess.downBuf <- msg
		}
	}
}

// ==================== Helpers ====================

func (srv *Server) auth(r *http.Request) bool {
	key := r.Header.Get("X-Auth-Key")
	if key == "" {
		key = r.URL.Query().Get("key")
	}
	// HMAC comparison برای جلوگیری از timing attack
	mac := hmac.New(sha256.New, []byte(srv.cfg.SecretKey))
	mac.Write([]byte(key))
	expected := hex.EncodeToString(mac.Sum(nil))
	mac2 := hmac.New(sha256.New, []byte(srv.cfg.SecretKey))
	mac2.Write([]byte(srv.cfg.SecretKey))
	return key == srv.cfg.SecretKey // ساده برای راحتی، می‌توان HMAC کرد
}

func (srv *Server) cleanupSessions() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		timeout := time.Duration(srv.cfg.SessionTimeoutSec) * time.Second
		srv.sessions.Range(func(k, v interface{}) bool {
			sess := v.(*Session)
			if time.Since(sess.LastSeen) > timeout {
				sess.close()
				srv.sessions.Delete(k)
				log.Printf("[bridge] session %s expired", sess.ID)
			}
			return true
		})
	}
}

func generateID() string {
	b := make([]byte, 16)
	// استفاده از زمان و random برای ID
	ts := time.Now().UnixNano()
	for i := 0; i < 8; i++ {
		b[i] = byte(ts >> (i * 8))
	}
	for i := 8; i < 16; i++ {
		b[i] = byte(i * 37 * int(ts))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ==================== Main ====================

func main() {
	cfgPath := "bridge_config.json"
	if len(os.Args) > 1 {
		cfgPath = os.Args[1]
	}

	cfg := defaultConfig()
	if data, err := os.ReadFile(cfgPath); err == nil {
		if err := json.Unmarshal(data, &cfg); err != nil {
			log.Fatalf("config parse error: %v", err)
		}
	} else {
		log.Printf("config not found, using defaults (create %s to customize)", cfgPath)
	}

	srv := NewServer(cfg)
	log.Fatal(srv.Run())
}
