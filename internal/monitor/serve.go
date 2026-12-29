package monitor

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/user/versaDeploy/internal/provision"
)

//go:embed web
var webFiles embed.FS

var pages = template.Must(template.ParseFS(webFiles, "web/*.html"))

const (
	sessionCookie = "__Host-versa-monitor"
	sessionFor    = 12 * time.Hour
	maxFails      = 5 // wrong passwords before an address must wait
	lockFor       = 15 * time.Minute
)

// Server is the dashboard: it shows what the collector wrote. It changes nothing itself:
// with provision.monitor.manage it passes the actions on to the collector (manage.go).
type Server struct {
	cfg       provision.MonitorSettings
	dir, data string
	socket    string
	allow     []netip.Prefix
	hashing   chan struct{} // bcrypt is slow on purpose: few at a time

	mu       sync.Mutex
	sessions map[[32]byte]*session // by the cookie's hash
	fails    map[netip.Prefix]*failures

	certMu   sync.Mutex
	cert     *tls.Certificate
	certTime time.Time
}

type session struct {
	expires time.Time
	token   string // of the collector, while administration is unlocked
}

type failures struct {
	n     int
	until time.Time // locked, or when the count is forgotten
}

// NewServer reads the settings the monitor step wrote in dir.
func NewServer(dir, data string) (*Server, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "config.json")) //nolint:gosec // our own settings
	if err != nil {
		return nil, err
	}
	s := &Server{dir: dir, data: data, socket: manageSocket, hashing: make(chan struct{}, 2), sessions: map[[32]byte]*session{}, fails: map[netip.Prefix]*failures{}}
	if err := json.Unmarshal(raw, &s.cfg); err != nil {
		return nil, fmt.Errorf("config.json: %w", err)
	}
	if s.cfg.PasswordHash == "" || s.cfg.User == "" {
		return nil, fmt.Errorf("config.json has no user or password")
	}
	for _, a := range s.cfg.Allow {
		p, err := netip.ParsePrefix(a)
		if err != nil {
			ip, err := netip.ParseAddr(a)
			if err != nil {
				return nil, fmt.Errorf("allow: %w", err) // never open wider than asked
			}
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		s.allow = append(s.allow, p.Masked())
	}
	return s, nil
}

// Listen serves the dashboard until ctx ends.
func (s *Server) Listen(ctx context.Context) error {
	l, err := net.Listen("tcp", fmt.Sprintf(":%d", s.cfg.Port))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 60 * time.Second,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0), // scanners' broken handshakes
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: s.certificate}}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ServeTLS(&allowListener{l, s}, "", ""); err != http.ErrServerClosed {
		return err
	}
	return nil
}

// allowListener drops the addresses out of provision.monitor.allow before they can say a word.
type allowListener struct {
	net.Listener
	s *Server
}

func (l *allowListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil || l.s.allowed(c.RemoteAddr().String()) {
			return c, err
		}
		c.Close()
	}
}

func (s *Server) allowed(remote string) bool {
	if len(s.allow) == 0 {
		return true
	}
	ip := remoteIP(remote)
	for _, p := range s.allow {
		if p.Contains(ip) {
			return true
		}
	}
	return ip.IsLoopback()
}

func remoteIP(remote string) netip.Addr {
	ap, _ := netip.ParseAddrPort(remote)
	return ap.Addr().Unmap().WithZone("")
}

// certificate reloads the files when the collector renews them.
func (s *Server) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.certMu.Lock()
	defer s.certMu.Unlock()
	certFile, keyFile := filepath.Join(s.dir, "tls", "cert.pem"), filepath.Join(s.dir, "tls", "key.pem")
	fi, err := os.Stat(keyFile) // written after the certificate
	if err != nil {
		return s.cert, err
	}
	if s.cert == nil || !fi.ModTime().Equal(s.certTime) {
		c, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			if s.cert != nil {
				return s.cert, nil // caught between both files
			}
			return nil, err
		}
		s.cert, s.certTime = &c, fi.ModTime()
	}
	return s.cert, nil
}

// Handler returns the dashboard's routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static := func(name, mime string) http.HandlerFunc {
		data, err := webFiles.ReadFile("web/" + name)
		if err != nil {
			panic(err) // embedded at build time
		}
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", mime)
			_, _ = w.Write(data)
		}
	}
	mux.HandleFunc("GET /style.css", static("style.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /app.js", static("app.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /manage.js", static("manage.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /icon.svg", static("icon.svg", "image/svg+xml"))
	mux.HandleFunc("GET /logo.webp", static("logo.webp", "image/webp"))
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		if s.signedIn(r) {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.page(w, http.StatusOK, "login.html", "")
	})
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil {
			s.mu.Lock()
			x := s.session(r)
			delete(s.sessions, sha256.Sum256([]byte(c.Value)))
			s.mu.Unlock()
			if x != nil && x.token != "" {
				s.lock(r.Context(), x.token)
			}
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})
	mux.Handle("GET /{$}", s.private(func(w http.ResponseWriter, _ *http.Request) { s.page(w, http.StatusOK, "index.html", "") }))
	mux.Handle("GET /api/state", s.private(func(w http.ResponseWriter, _ *http.Request) {
		data, err := os.ReadFile(filepath.Join(s.data, "state.json"))
		if err != nil {
			http.Error(w, `{"error":"no data yet"}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
	}))
	mux.Handle("GET /api/history", s.private(s.history))
	if s.cfg.Manage {
		mux.Handle("POST /api/manage/unlock", s.private(s.unlock))
		mux.Handle("/api/manage/", s.private(s.manage(manageProxy(s.socket))))
	}

	csrf := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		csrf.Handler(mux).ServeHTTP(w, r)
	})
}

func (s *Server) page(w http.ResponseWriter, code int, name, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = pages.ExecuteTemplate(w, name, struct {
		Lang, Message string
		ES, Manage    bool
	}{s.cfg.Language, message, s.cfg.Language == "es", s.cfg.Manage})
}

func (s *Server) signedIn(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.session(r) != nil
}

// session returns the request's session; s.mu is held.
func (s *Server) session(r *http.Request) *session {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	key := sha256.Sum256([]byte(c.Value))
	x := s.sessions[key]
	if x != nil && time.Now().After(x.expires) {
		delete(s.sessions, key)
		return nil
	}
	return x
}

// manageProxy reaches the collector's socket.
func manageProxy(socket string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL.Scheme, p.Out.URL.Host = "http", "collector"
			p.Out.Header.Del("Cookie") // the browser's session stays here
			p.Out.Header.Set("X-Versa-IP", remoteIP(p.In.RemoteAddr).String())
		},
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("manage: %v", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"unavailable"}`))
		},
	}
}

// manage passes an action on with the session's token, which the browser never sees.
func (s *Server) manage(proxy *httputil.ReverseProxy) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		token := ""
		if x := s.session(r); x != nil {
			token = x.token
		}
		s.mu.Unlock()
		r.Header.Set("X-Versa-Token", token)
		// uploads, downloads and a slow restart take longer than a page
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(10 * time.Minute))
		_ = rc.SetWriteDeadline(time.Now().Add(10 * time.Minute))
		proxy.ServeHTTP(w, r)
	}
}

// lock ends the administration in the collector too.
func (s *Server) lock(ctx context.Context, token string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://collector/api/manage/lock", http.NoBody)
	if err == nil {
		req.Header.Set("X-Versa-Token", token)
		var res *http.Response
		if res, err = (&http.Client{Transport: manageProxy(s.socket).Transport, Timeout: 5 * time.Second}).Do(req); err == nil {
			err = res.Body.Close()
		}
	}
	if err != nil {
		log.Printf("lock: %v", err)
	}
}

// unlock keeps the collector's token in the session.
func (s *Server) unlock(w http.ResponseWriter, r *http.Request) {
	p := manageProxy(s.socket)
	p.ModifyResponse = func(res *http.Response) error {
		if res.StatusCode != http.StatusOK {
			return nil
		}
		var out struct{ Token string }
		err := json.NewDecoder(io.LimitReader(res.Body, 4<<10)).Decode(&out)
		_ = res.Body.Close()
		if err != nil {
			return err
		}
		s.mu.Lock()
		if x := s.session(r); x != nil {
			x.token = out.Token
		}
		s.mu.Unlock()
		const ok = `{"ok":true}`
		res.Body, res.ContentLength = io.NopCloser(strings.NewReader(ok)), int64(len(ok))
		res.Header.Set("Content-Length", strconv.Itoa(len(ok)))
		return nil
	}
	p.ServeHTTP(w, r)
}

func (s *Server) private(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case s.signedIn(r):
			next(w, r)
		case r.URL.Path == "/":
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		default:
			http.Error(w, `{"error":"sign in"}`, http.StatusUnauthorized)
		}
	})
}

// client groups an address for the lock: an IPv6 customer owns a whole /64.
func client(r *http.Request) netip.Prefix {
	ip := remoteIP(r.RemoteAddr)
	bits := 32
	if ip.Is6() {
		bits = 64
	}
	p, _ := ip.Prefix(bits)
	return p
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	text := func(en, es string) string {
		if s.cfg.Language == "es" {
			return es
		}
		return en
	}
	who := client(r)
	// counted before checking the password, so parallel attempts can't slip through
	if !s.attempt(who) {
		w.Header().Set("Retry-After", fmt.Sprint(int(lockFor.Seconds())))
		s.page(w, http.StatusTooManyRequests, "login.html", text("Too many attempts: wait 15 minutes", "Demasiados intentos: espera 15 minutos"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	user, pass := r.PostFormValue("username"), r.PostFormValue("password")
	select {
	case s.hashing <- struct{}{}:
	case <-r.Context().Done():
		return
	case <-time.After(5 * time.Second):
		s.page(w, http.StatusServiceUnavailable, "login.html", text("Busy: try again", "Ocupado: intenta de nuevo"))
		return
	}
	// the hash is always computed: the time doesn't tell whether the user exists
	passOK := bcrypt.CompareHashAndPassword([]byte(s.cfg.PasswordHash), []byte(pass)) == nil
	<-s.hashing
	if userOK := subtle.ConstantTimeCompare([]byte(user), []byte(s.cfg.User)) == 1; !passOK || !userOK {
		log.Printf("wrong user or password from %s", who.Addr())
		s.page(w, http.StatusUnauthorized, "login.html", text("Wrong user or password", "Usuario o clave incorrectos"))
		return
	}
	token := make([]byte, 32)
	_, _ = rand.Read(token) // never fails (crypto/rand)
	value := base64.RawURLEncoding.EncodeToString(token)
	s.mu.Lock()
	delete(s.fails, who)
	now := time.Now()
	for k, x := range s.sessions {
		if now.After(x.expires) {
			delete(s.sessions, k)
		}
	}
	s.sessions[sha256.Sum256([]byte(value))] = &session{expires: now.Add(sessionFor)}
	s.mu.Unlock()
	log.Printf("sign-in from %s", who.Addr())
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: int(sessionFor.Seconds()), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// attempt counts a try from p and reports whether it may go on.
func (s *Server) attempt(p netip.Prefix) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, f := range s.fails {
		if now.After(f.until) {
			delete(s.fails, k)
		}
	}
	f := s.fails[p]
	if f == nil {
		if len(s.fails) >= 10_000 { // a flood of addresses must not keep a new one (the admin) out
			var oldest netip.Prefix
			for k, f := range s.fails {
				if o := s.fails[oldest]; o == nil || f.until.Before(o.until) {
					oldest = k
				}
			}
			delete(s.fails, oldest)
		}
		f = &failures{}
		s.fails[p] = f
	}
	if f.n >= maxFails {
		return false
	}
	f.n++
	f.until = now.Add(lockFor)
	return true
}

func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	ranges := map[string]struct {
		file string
		d    time.Duration
	}{"1h": {minuteFile, time.Hour}, "24h": {minuteFile, 24 * time.Hour}, "7d": {tenFile, 7 * 24 * time.Hour}, "30d": {tenFile, 30 * 24 * time.Hour}}
	q, ok := ranges[r.URL.Query().Get("range")]
	if !ok {
		http.Error(w, `{"error":"range: 1h, 24h, 7d or 30d"}`, http.StatusBadRequest)
		return
	}
	points, err := readPoints(filepath.Join(s.data, q.file))
	if err != nil && !os.IsNotExist(err) {
		http.Error(w, `{"error":"no data"}`, http.StatusInternalServerError)
		return
	}
	slices.SortStableFunc(points, func(a, b Point) int { return cmp.Compare(a.T, b.T) }) // the clock may have gone back
	since := time.Now().Add(-q.d).Unix()
	i := 0
	for i < len(points) && points[i].T < since {
		i++
	}
	points = points[i:]
	// the browser draws some 700 pixels: a point per pixel is enough
	if n := len(points) / 720; n > 0 {
		var out []Point
		for i := 0; i < len(points); i += n + 1 {
			out = append(out, average(points[i:min(i+n+1, len(points))]))
		}
		points = out
	}
	if points == nil {
		points = []Point{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(points)
}
