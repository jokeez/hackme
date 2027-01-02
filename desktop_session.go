package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Desktop dashboard trust is a secret the caller must hold, not spoofable
// browser headers. The launcher reads a one-time bootstrap secret from a 0600
// file and opens the dashboard with that secret. The page exchanges it for an
// HttpOnly SameSite=Strict cookie. Mutating desktop routes accept that cookie
// or the admin token. Loopback + literal Host checks stay in place.

const (
	desktopSessionCookieName = "hackme_desktop_session"
	desktopBootstrapQuery    = "hm_boot"
	desktopBootstrapFileName = "desktop_bootstrap.secret"
	desktopSessionTTL        = 12 * time.Hour
)

type desktopSessionState struct {
	mu        sync.Mutex
	dataDir   string
	bootstrap string
	sessions  map[string]time.Time
}

var desktopSessions desktopSessionState

func desktopRandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("desktop session: crypto/rand failed")
	}
	return hex.EncodeToString(b)
}

func desktopBootstrapPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(dataDir, desktopBootstrapFileName)
}

func writeDesktopBootstrapFile(dataDir, secret string) {
	path := desktopBootstrapPath(dataDir)
	if path == "" || secret == "" {
		return
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(secret+"\n"), 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
	_ = os.Chmod(path, 0o600)
}

func initDesktopSession(dataDir string) {
	if !envBool("HACKME_DESKTOP_MODE", false) {
		return
	}
	desktopSessions.mu.Lock()
	defer desktopSessions.mu.Unlock()
	desktopSessions.dataDir = strings.TrimSpace(dataDir)
	desktopSessions.sessions = make(map[string]time.Time)
	desktopSessions.bootstrap = desktopRandomHex(32)
	writeDesktopBootstrapFile(desktopSessions.dataDir, desktopSessions.bootstrap)
}

func ensureDesktopSession() {
	if !envBool("HACKME_DESKTOP_MODE", false) {
		return
	}
	desktopSessions.mu.Lock()
	defer desktopSessions.mu.Unlock()
	if desktopSessions.bootstrap != "" && desktopSessions.sessions != nil {
		return
	}
	if desktopSessions.sessions == nil {
		desktopSessions.sessions = make(map[string]time.Time)
	}
	if desktopSessions.bootstrap == "" {
		desktopSessions.bootstrap = desktopRandomHex(32)
		writeDesktopBootstrapFile(desktopSessions.dataDir, desktopSessions.bootstrap)
	}
}

func rotateDesktopBootstrapLocked() {
	desktopSessions.bootstrap = desktopRandomHex(32)
	writeDesktopBootstrapFile(desktopSessions.dataDir, desktopSessions.bootstrap)
}

func pruneDesktopSessionsLocked(now time.Time) {
	for id, exp := range desktopSessions.sessions {
		if !exp.After(now) {
			delete(desktopSessions.sessions, id)
		}
	}
}

func desktopSessionCookieValue(r *http.Request) string {
	if r == nil {
		return ""
	}
	c, err := r.Cookie(desktopSessionCookieName)
	if err != nil || c == nil {
		return ""
	}
	return strings.TrimSpace(c.Value)
}

// desktopSessionOK is true when the request carries a live desktop session cookie
// on loopback with a literal loopback Host. Forged Origin / Referer / Sec-Fetch-Site
// headers are not enough.
func desktopSessionOK(r *http.Request) bool {
	if !envBool("HACKME_DESKTOP_MODE", false) || !requestFromLoopback(r) || !requestHostIsLoopbackLiteral(r) {
		return false
	}
	ensureDesktopSession()
	got := desktopSessionCookieValue(r)
	if got == "" {
		return false
	}
	now := time.Now()
	desktopSessions.mu.Lock()
	defer desktopSessions.mu.Unlock()
	pruneDesktopSessionsLocked(now)
	exp, ok := desktopSessions.sessions[got]
	return ok && exp.After(now)
}

func desktopAdminTokenOK(r *http.Request) bool {
	expected := adminTokenFromEnv()
	if expected == "" {
		return false
	}
	return secretsEqualConstantTime(extractAdminSecret(r), expected)
}

// desktopTrustedCaller is the desktop mutating-route credential: admin token or
// the HttpOnly session cookie issued after bootstrap exchange.
func desktopTrustedCaller(r *http.Request) bool {
	return desktopAdminTokenOK(r) || desktopSessionOK(r)
}

func setDesktopSessionCookie(w http.ResponseWriter, id string) {
	http.SetCookie(w, &http.Cookie{
		Name:     desktopSessionCookieName,
		Value:    id,
		Path:     "/",
		MaxAge:   int(desktopSessionTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   false, // desktop dashboard is loopback HTTP
	})
}

func readDesktopBootstrapPresented(r *http.Request) string {
	if r == nil {
		return ""
	}
	if s := strings.TrimSpace(r.Header.Get("X-HackMe-Desktop-Bootstrap")); s != "" {
		return s
	}
	if r.Body != nil && r.Method == http.MethodPost {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err == nil && len(raw) > 0 {
			var in struct {
				Bootstrap string `json:"bootstrap"`
			}
			if json.Unmarshal(raw, &in) == nil {
				if s := strings.TrimSpace(in.Bootstrap); s != "" {
					return s
				}
			}
		}
	}
	return strings.TrimSpace(r.URL.Query().Get(desktopBootstrapQuery))
}

func handleDesktopSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !envBool("HACKME_DESKTOP_MODE", false) || !requestFromLoopback(r) || !requestHostIsLoopbackLiteral(r) {
		http.NotFound(w, r)
		return
	}
	if !desktopMutatingOriginOK(r) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "desktop session requires same-origin",
			"code":  "desktop_origin_required",
		})
		return
	}
	ensureDesktopSession()
	presented := readDesktopBootstrapPresented(r)
	desktopSessions.mu.Lock()
	want := desktopSessions.bootstrap
	ok := presented != "" && want != "" && len(presented) == len(want) &&
		subtle.ConstantTimeCompare([]byte(presented), []byte(want)) == 1
	if !ok {
		desktopSessions.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "desktop bootstrap secret required",
			"code":  "desktop_bootstrap_required",
		})
		return
	}
	id := desktopRandomHex(32)
	if desktopSessions.sessions == nil {
		desktopSessions.sessions = make(map[string]time.Time)
	}
	desktopSessions.sessions[id] = time.Now().Add(desktopSessionTTL)
	rotateDesktopBootstrapLocked()
	desktopSessions.mu.Unlock()

	setDesktopSessionCookie(w, id)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"session": true,
	})
}

// desktopBootstrapForTest returns the current one-time bootstrap secret.
func desktopBootstrapForTest() string {
	ensureDesktopSession()
	desktopSessions.mu.Lock()
	defer desktopSessions.mu.Unlock()
	return desktopSessions.bootstrap
}

func resetDesktopSessionForTest() {
	desktopSessions.mu.Lock()
	defer desktopSessions.mu.Unlock()
	desktopSessions.dataDir = ""
	desktopSessions.bootstrap = ""
	desktopSessions.sessions = nil
}

func mintDesktopSessionCookieForTest() *http.Cookie {
	ensureDesktopSession()
	id := desktopRandomHex(32)
	desktopSessions.mu.Lock()
	if desktopSessions.sessions == nil {
		desktopSessions.sessions = make(map[string]time.Time)
	}
	desktopSessions.sessions[id] = time.Now().Add(desktopSessionTTL)
	desktopSessions.mu.Unlock()
	return &http.Cookie{Name: desktopSessionCookieName, Value: id}
}

func attachDesktopSessionForTest(req *http.Request) {
	if req == nil {
		return
	}
	req.AddCookie(mintDesktopSessionCookieForTest())
}
