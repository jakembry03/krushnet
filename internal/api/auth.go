package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"

	"krushnet/internal/store"
)

const (
	sessionCookie = "krushnet_session"
	sessionTTL    = 7 * 24 * time.Hour
	csrfHeader    = "X-CSRF-Token"
	minPassword   = 10
)

// argon2id parameters (OWASP-recommended baseline).
const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
	argonSaltLen = 16
)

// HashPassword returns an encoded argon2id hash.
func HashPassword(pw string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// VerifyPassword checks pw against an encoded argon2id hash in constant time.
func VerifyPassword(pw, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	var mem, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &t, &p); err != nil {
		return false
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, mem, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash is verified against when the username doesn't exist, so timing doesn't reveal it.
var dummyHash, _ = HashPassword("krushnet-dummy-password")

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

func validatePassword(pw string) error {
	if len([]rune(pw)) < minPassword {
		return fmt.Errorf("password must be at least %d characters", minPassword)
	}
	if len(pw) > 256 {
		return errors.New("password is too long")
	}
	return nil
}

// ---- login rate limiting ----

type limiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
}

const (
	maxFailures   = 5
	failureWindow = 15 * time.Minute
)

func newLimiter() *limiter { return &limiter{failures: map[string][]time.Time{}} }

func (l *limiter) prune(key string, now time.Time) []time.Time {
	fs := l.failures[key]
	i := 0
	for _, f := range fs {
		if now.Sub(f) < failureWindow {
			fs[i] = f
			i++
		}
	}
	fs = fs[:i]
	if len(fs) == 0 {
		delete(l.failures, key)
	} else {
		l.failures[key] = fs
	}
	return fs
}

// blocked reports whether key has too many recent failures, and for how long.
func (l *limiter) blocked(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fs := l.prune(key, now)
	if len(fs) < maxFailures {
		return false, 0
	}
	return true, failureWindow - now.Sub(fs[0])
}

func (l *limiter) fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(key, now)
	l.failures[key] = append(l.failures[key], now)
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	delete(l.failures, key)
	l.mu.Unlock()
}

// ---- sessions ----

type ctxKey int

const sessionKey ctxKey = 0

type authSession struct {
	store.Session
	Username string
}

func sessionFrom(ctx context.Context) authSession {
	s, _ := ctx.Value(sessionKey).(authSession)
	return s
}

func (a *API) startSession(w http.ResponseWriter, r *http.Request, userID int64) (string, error) {
	tok, err := randomToken()
	if err != nil {
		return "", err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", err
	}
	exp := time.Now().Add(sessionTTL)
	if err := a.st.CreateSession(r.Context(), store.Session{TokenHash: hashToken(tok), UserID: userID, CSRF: csrf, Expires: exp.Unix()}); err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: tok, Path: "/", Expires: exp,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: a.secureCookie,
	})
	return csrf, nil
}

func (a *API) loadSession(r *http.Request) (authSession, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return authSession{}, false
	}
	se, err := a.st.GetSession(r.Context(), hashToken(c.Value))
	if err != nil || se.Expires < time.Now().Unix() {
		return authSession{}, false
	}
	u, err := a.st.GetAdmin(r.Context(), se.UserID)
	if err != nil {
		return authSession{}, false
	}
	return authSession{Session: se, Username: u.Username}, true
}

// requireAuth rejects requests without a valid session, and state-changing requests
// without the session's CSRF token.
func (a *API) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		se, ok := a.loadSession(r)
		if !ok {
			writeErr(w, http.StatusUnauthorized, "not logged in")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			tok := r.Header.Get(csrfHeader)
			if tok == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(se.CSRF)) != 1 {
				writeErr(w, http.StatusForbidden, "missing or invalid CSRF token")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey, se)))
	})
}

func (a *API) clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: a.secureCookie})
}

// ---- handlers ----

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (a *API) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	n, err := a.st.CountAdmins(r.Context())
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"needs_setup": n == 0})
}

func (a *API) handleSetup(w http.ResponseWriter, r *http.Request) {
	var c credentials
	if !decode(w, r, &c) {
		return
	}
	c.Username = strings.TrimSpace(c.Username)
	if c.Username == "" {
		writeErr(w, http.StatusBadRequest, "username is required")
		return
	}
	if err := validatePassword(c.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	n, err := a.st.CountAdmins(r.Context())
	if err != nil {
		writeInternal(w, err)
		return
	}
	if n > 0 {
		writeErr(w, http.StatusConflict, "setup is already complete")
		return
	}
	h, err := HashPassword(c.Password)
	if err != nil {
		writeInternal(w, err)
		return
	}
	id, err := a.st.CreateAdmin(r.Context(), c.Username, h)
	if err != nil {
		writeInternal(w, err)
		return
	}
	csrf, err := a.startSession(w, r, id)
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"username": c.Username, "csrf": csrf})
}

func (a *API) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)
	if blocked, wait := a.limiter.blocked(ip, time.Now()); blocked {
		w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
		writeErr(w, http.StatusTooManyRequests, "too many failed logins; try again later")
		return
	}
	var c credentials
	if !decode(w, r, &c) {
		return
	}
	u, err := a.st.GetAdminByName(r.Context(), strings.TrimSpace(c.Username))
	hash := u.PWHash
	if err != nil {
		hash = dummyHash
	}
	if !VerifyPassword(c.Password, hash) || err != nil {
		a.limiter.fail(ip, time.Now())
		writeErr(w, http.StatusUnauthorized, "wrong username or password")
		return
	}
	a.limiter.reset(ip)
	csrf, err := a.startSession(w, r, u.ID)
	if err != nil {
		writeInternal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"username": u.Username, "csrf": csrf})
}

func (a *API) handleLogout(w http.ResponseWriter, r *http.Request) {
	se := sessionFrom(r.Context())
	if err := a.st.DeleteSession(r.Context(), se.TokenHash); err != nil {
		writeInternal(w, err)
		return
	}
	a.clearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) handleSession(w http.ResponseWriter, r *http.Request) {
	se, ok := a.loadSession(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not logged in")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"username": se.Username, "csrf": se.CSRF})
}

func (a *API) handlePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decode(w, r, &body) {
		return
	}
	se := sessionFrom(r.Context())
	u, err := a.st.GetAdmin(r.Context(), se.UserID)
	if err != nil {
		writeInternal(w, err)
		return
	}
	if !VerifyPassword(body.Current, u.PWHash) {
		writeErr(w, http.StatusForbidden, "current password is wrong")
		return
	}
	if err := validatePassword(body.New); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	h, err := HashPassword(body.New)
	if err != nil {
		writeInternal(w, err)
		return
	}
	if err := a.st.SetAdminPassword(r.Context(), u.ID, h); err != nil {
		writeInternal(w, err)
		return
	}
	// Log out every other session.
	if err := a.st.DeleteUserSessions(r.Context(), u.ID, se.TokenHash); err != nil {
		writeInternal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
