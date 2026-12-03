package admin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/yreidev/vernier/internal/admin/gen"

	"github.com/alexedwards/argon2id"
)

const (
	SessionCookieName = "vernier_session"
	DefaultSessionTTL = 7 * 24 * time.Hour
)

type authContextKey struct{}

// AuthManager handles Argon2id admin password verification and HMAC-SHA256 signed session cookies.
type AuthManager struct {
	passwordHash  string
	sessionSecret []byte
	ttl           time.Duration
	nowFn         func() time.Time
}

// NewAuthManager initializes an AuthManager.
// If passwordOrHash already starts with "$argon2id$", it is used directly; otherwise it is hashed with Argon2id.
func NewAuthManager(passwordOrHash string, sessionSecret []byte, ttl time.Duration) (*AuthManager, error) {
	return NewAuthManagerWithParams(passwordOrHash, sessionSecret, ttl, argon2id.DefaultParams)
}

// NewAuthManagerWithParams allows customizing Argon2id parameters (e.g. faster params in unit tests).
func NewAuthManagerWithParams(passwordOrHash string, sessionSecret []byte, ttl time.Duration, params *argon2id.Params) (*AuthManager, error) {
	if passwordOrHash == "" {
		return nil, errors.New("admin password must not be empty")
	}

	hash := passwordOrHash
	if !strings.HasPrefix(passwordOrHash, "$argon2id$") {
		if params == nil {
			params = argon2id.DefaultParams
		}
		var err error
		hash, err = argon2id.CreateHash(passwordOrHash, params)
		if err != nil {
			return nil, fmt.Errorf("hash admin password: %w", err)
		}
	}

	secret := make([]byte, len(sessionSecret))
	copy(secret, sessionSecret)
	if len(secret) == 0 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return nil, fmt.Errorf("generate session secret: %w", err)
		}
	}

	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}

	return &AuthManager{
		passwordHash:  hash,
		sessionSecret: secret,
		ttl:           ttl,
		nowFn:         time.Now,
	}, nil
}

// VerifyPassword checks a plaintext password against the stored Argon2id hash.
func (a *AuthManager) VerifyPassword(password string) bool {
	if password == "" {
		return false
	}
	match, err := argon2id.ComparePasswordAndHash(password, a.passwordHash)
	return err == nil && match
}

// IssueSessionToken mints a signed HMAC-SHA256 session token.
func (a *AuthManager) IssueSessionToken() (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate session nonce: %w", err)
	}
	now := a.nowFn().UTC()
	exp := now.Add(a.ttl)
	rawPayload := fmt.Sprintf("%d.%d.%s", now.Unix(), exp.Unix(), hex.EncodeToString(nonce))
	encodedPayload := base64.RawURLEncoding.EncodeToString([]byte(rawPayload))
	sig := a.sign(encodedPayload)
	return encodedPayload + "." + sig, nil
}

// ValidateSessionToken verifies signature and expiration of a session token.
func (a *AuthManager) ValidateSessionToken(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}

	expectedSig := a.sign(parts[0])
	if !hmac.Equal([]byte(parts[1]), []byte(expectedSig)) {
		return false
	}

	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return false
	}

	fields := strings.Split(string(raw), ".")
	if len(fields) != 3 {
		return false
	}

	issuedAt, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return false
	}
	expiresAt, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return false
	}

	nowUnix := a.nowFn().UTC().Unix()
	if nowUnix > expiresAt || issuedAt > nowUnix+60 {
		return false
	}
	return true
}

func (a *AuthManager) sign(encodedPayload string) string {
	mac := hmac.New(sha256.New, a.sessionSecret)
	_, _ = mac.Write([]byte(encodedPayload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// SetSessionCookie writes an HttpOnly SameSite=Lax signed session cookie onto w.
func (a *AuthManager) SetSessionCookie(w http.ResponseWriter, r *http.Request) error {
	token, err := a.IssueSessionToken()
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
		MaxAge:   int(a.ttl.Seconds()),
	})
	return nil
}

// ClearSessionCookie invalidates the Vernier session cookie in the browser.
func (a *AuthManager) ClearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

// Middleware enforces session cookie authentication on all admin routes except /auth/status and /auth/login.
func (a *AuthManager) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authed := false
		if c, err := r.Cookie(SessionCookieName); err == nil && a.ValidateSessionToken(c.Value) {
			authed = true
		}

		ctx := context.WithValue(r.Context(), authContextKey{}, authed)
		if isPublicAdminPath(r.URL.Path) {
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		if !authed {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "authentication required", "")
			return
		}

		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// StrictCookieMiddleware sets or clears the session cookie for LoginAdmin / LogoutAdmin strict handlers.
func (a *AuthManager) StrictCookieMiddleware() gen.StrictMiddlewareFunc {
	return func(f gen.StrictHandlerFunc, operationID string) gen.StrictHandlerFunc {
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			resp, err := f(ctx, w, r, request)
			if err != nil {
				return resp, err
			}
			switch operationID {
			case "LoginAdmin":
				if _, ok := resp.(gen.LoginAdmin200JSONResponse); ok {
					if cookieErr := a.SetSessionCookie(w, r); cookieErr != nil {
						return nil, cookieErr
					}
				}
			case "LogoutAdmin":
				if _, ok := resp.(gen.LogoutAdmin204Response); ok {
					a.ClearSessionCookie(w, r)
				}
			}
			return resp, nil
		}
	}
}

// IsAuthenticated reports whether the request context carries a verified admin session.
func IsAuthenticated(ctx context.Context) bool {
	v, _ := ctx.Value(authContextKey{}).(bool)
	return v
}

func isPublicAdminPath(p string) bool {
	return p == "/api/admin/auth/status" ||
		p == "/api/admin/auth/login" ||
		p == "/auth/status" ||
		p == "/auth/login"
}

func isSecureRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func writeAPIError(w http.ResponseWriter, status int, code, message, detail string) {
	payload := gen.ApiError{
		Code:    code,
		Message: message,
	}
	if detail != "" {
		payload.Detail = &detail
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
