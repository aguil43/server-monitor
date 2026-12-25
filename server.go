package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

//go:embed web
var webFS embed.FS

const (
	cookieName  = "srvmon_session"
	sessionLife = 12 * time.Hour
	maxFails    = 5
	lockTime    = time.Minute
)

type loginFails struct {
	n     int
	until time.Time
}

type server struct {
	cfg Config
	src Source

	mu       sync.Mutex
	sessions map[[32]byte]time.Time
	fails    map[string]*loginFails
	hashing  chan struct{} // limita los cálculos de hash simultáneos
}

func newServer(cfg Config, src Source) *server {
	return &server{cfg: cfg, src: src, sessions: map[[32]byte]time.Time{}, fails: map[string]*loginFails{},
		hashing: make(chan struct{}, 2)}
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(static)) // sin datos: el contenido llega por la API
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.auth(s.logout))
	mux.HandleFunc("GET /api/snapshot", s.auth(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.src.Snapshot()
		reply(w, v, err)
	}))
	mux.HandleFunc("GET /api/history", s.auth(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.src.History(r.URL.Query().Get("range"))
		reply(w, v, err)
	}))
	mux.HandleFunc("GET /api/logs", s.auth(func(w http.ResponseWriter, r *http.Request) {
		kind := r.URL.Query().Get("kind")
		if kind != KindAccess {
			kind = KindSystem
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if n < 1 || n > maxAccess {
			n = 500
		}
		v, err := s.src.Logs(kind, n)
		reply(w, v, err)
	}))
	mux.HandleFunc("GET /api/alerts", s.auth(func(w http.ResponseWriter, r *http.Request) {
		v, err := s.src.Alerts()
		reply(w, v, err)
	}))
	mux.HandleFunc("GET /api/stream", s.auth(s.stream))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *server) valid(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	k := sha256.Sum256([]byte(c.Value))
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[k]
	if ok && time.Now().After(exp) {
		delete(s.sessions, k)
		ok = false
	}
	return ok
}

func (s *server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.valid(r) {
			http.Error(w, "no autorizado", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// allow reserva un intento de acceso para la IP, o lo rechaza si está bloqueada.
func (s *server) allow(ip string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, f := range s.fails {
		if now.After(f.until) {
			delete(s.fails, k)
		}
	}
	f := s.fails[ip]
	if f == nil {
		f = &loginFails{}
		s.fails[ip] = f
	}
	if f.n >= maxFails {
		return false
	}
	f.n++
	f.until = now.Add(lockTime)
	return true
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if !s.allow(ip) {
		http.Error(w, "Demasiados intentos. Espera un minuto.", http.StatusTooManyRequests)
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		http.Error(w, "petición no válida", http.StatusBadRequest)
		return
	}
	s.hashing <- struct{}{}
	ok := checkPassword(s.cfg.PasswordHash, body.Password)
	<-s.hashing
	if !ok {
		log.Printf("acceso web rechazado desde %s", ip)
		http.Error(w, "Contraseña incorrecta", http.StatusUnauthorized)
		return
	}
	tok := rand.Text() + rand.Text()
	s.mu.Lock()
	delete(s.fails, ip)
	now := time.Now()
	for k, exp := range s.sessions {
		if now.After(exp) {
			delete(s.sessions, k)
		}
	}
	s.sessions[sha256.Sum256([]byte(tok))] = now.Add(sessionLife)
	s.mu.Unlock()
	log.Printf("acceso web desde %s", ip)
	s.setCookie(w, tok, int(sessionLife.Seconds()))
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) setCookie(w http.ResponseWriter, v string, age int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: v, Path: "/", MaxAge: age, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: s.cfg.TLSCert != ""})
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	c, _ := r.Cookie(cookieName)
	s.mu.Lock()
	delete(s.sessions, sha256.Sum256([]byte(c.Value)))
	s.mu.Unlock()
	s.setCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, ": ok\n\n")
	rc.Flush()
	for ev := range s.src.Subscribe(r.Context()) {
		if !s.valid(r) { // sesión cerrada o caducada
			return
		}
		name, v := "snapshot", any(ev.Snapshot)
		if ev.Log != nil {
			name, v = "log", ev.Log
		} else if ev.Alert != nil {
			name, v = "alert", ev.Alert
		}
		b, _ := json.Marshal(v)
		rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b); err != nil {
			return
		}
		if rc.Flush() != nil {
			return
		}
	}
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func serve(ctx context.Context, cfg Config, alertFile string) error {
	if cfg.PasswordHash == "" {
		return errors.New("no hay contraseña configurada: ejecuta primero `srvmon init`")
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("no se puede abrir %s: %w. Si lo usa otro programa, elige otro puerto con `srvmon install --listen IP:PUERTO`", cfg.Listen, err)
	}
	e := newEngine(cfg, alertFile)
	e.run(ctx)
	watchServers(ctx, e)
	if cfg.Phone.Enabled {
		go runPhones(ctx, cfg.Phone, e)
	}
	srv := &http.Server{Handler: newServer(cfg, e).handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}()
	scheme := "http"
	if cfg.TLSCert != "" {
		scheme = "https"
	}
	log.Printf("interfaz web en %s://%s", scheme, ln.Addr())
	if scheme == "http" && !isLoopback(cfg.Listen) {
		log.Print("AVISO: sin TLS la contraseña viaja sin cifrar; úsalo solo en una red de confianza o VPN, o configura tls_cert y tls_key")
	}
	if cfg.TLSCert != "" {
		err = srv.ServeTLS(ln, cfg.TLSCert, cfg.TLSKey)
	} else {
		err = srv.Serve(ln)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
