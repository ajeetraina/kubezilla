package dashboard

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDCConfig turns on sign-in for a shared (in-cluster) dashboard. Every
// Kubernetes request is then made by impersonating the signed-in user, so the
// cluster's own RBAC decides what each person can see and do.
type OIDCConfig struct {
	Issuer       string
	ClientID     string
	ClientSecret string // optional: public clients rely on PKCE alone
	RedirectURL  string // e.g. https://kubezilla.example.com/auth/callback
	// UsernameClaim is the ID-token claim used as the Kubernetes user name
	// (default "email"); GroupsClaim holds the groups (default "groups").
	UsernameClaim string
	GroupsClaim   string
	// Prefixes are prepended to the user name and to each group, to keep
	// OIDC identities apart from others (like the API server's
	// --oidc-username-prefix / --oidc-groups-prefix).
	UsernamePrefix string
	GroupsPrefix   string
	// Scopes requested in addition to "openid" (default: email, profile, groups).
	Scopes []string
	// SessionKey encrypts and authenticates session cookies. Replicas behind
	// one Service must share it. Any length; it is stretched with SHA-256.
	SessionKey []byte
	// SessionTTL bounds a sign-in (default 8h).
	SessionTTL time.Duration
}

const (
	sessionCookie = "kz_session"
	flowCookie    = "kz_oidc_flow"
	maxCookieLen  = 3800
)

type identity struct {
	Name   string   `json:"u"`
	Groups []string `json:"g,omitempty"`
	Expiry int64    `json:"exp"`
}

type userKey struct{}

// userOf returns the signed-in user of a request (zero value outside OIDC mode).
func userOf(ctx context.Context) identity {
	id, _ := ctx.Value(userKey{}).(identity)
	return id
}

// recordAudit records an action, attributed to the signed-in user if any.
func (s *Server) recordAudit(ctx context.Context, action, target string, err error) {
	if user := userOf(ctx).Name; user != "" {
		s.audit.recordAs(user, action, target, err)
		return
	}
	s.audit.record(action, target, err)
}

type authenticator struct {
	cfg      OIDCConfig
	verifier *oidc.IDTokenVerifier
	oauth    oauth2.Config
	aead     cipher.AEAD
}

// SetupOIDC discovers the issuer and prepares sign-in. ListenAndServe calls
// it when Options.OIDC is set; until it succeeds every request is refused.
func (s *Server) SetupOIDC(ctx context.Context) error {
	c := s.opts.OIDC
	if c == nil {
		return nil
	}
	if c.Issuer == "" || c.ClientID == "" || c.RedirectURL == "" {
		return errors.New("OIDC needs an issuer, a client ID and a redirect URL")
	}
	cfg := *c
	if cfg.UsernameClaim == "" {
		cfg.UsernameClaim = "email"
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 8 * time.Hour
	}
	if len(cfg.SessionKey) == 0 {
		cfg.SessionKey = make([]byte, 32)
		if _, err := rand.Read(cfg.SessionKey); err != nil {
			return err
		}
		log.Printf("dashboard: no --session-key set; generated one, so sign-ins end when the process restarts")
	}
	if len(cfg.SessionKey) < 16 {
		return errors.New("the session key must be at least 16 bytes")
	}
	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{"email", "profile", "groups"}
	}

	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return fmt.Errorf("OIDC discovery for %s: %w", cfg.Issuer, err)
	}
	key := sha256.Sum256(cfg.SessionKey)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	s.auth = &authenticator{
		cfg:      cfg,
		verifier: provider.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		oauth: oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.RedirectURL,
			Endpoint:     provider.Endpoint(),
			Scopes:       append([]string{oidc.ScopeOpenID}, scopes...),
		},
		aead: aead,
	}
	return nil
}

func (s *Server) registerAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /api/me", s.handleMe)
	if s.opts.OIDC == nil {
		return
	}
	mux.HandleFunc("GET /auth/login", s.handleLogin)
	mux.HandleFunc("GET /auth/callback", s.handleCallback)
	mux.HandleFunc("POST /auth/logout", s.handleLogout)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	if s.opts.OIDC == nil {
		writeJSON(w, map[string]any{"login": false})
		return
	}
	id := userOf(r.Context())
	writeJSON(w, map[string]any{"login": true, "user": id.Name, "groups": nonNilStrings(id.Groups), "expires": time.Unix(id.Expiry, 0).UTC()})
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// ---- sealed cookies ----

func (a *authenticator) seal(purpose string, v any) (string, error) {
	plain, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(a.aead.Seal(nonce, nonce, plain, []byte(purpose))), nil
}

func (a *authenticator) open(purpose, sealed string, v any) error {
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil || len(raw) < a.aead.NonceSize() {
		return errors.New("malformed cookie")
	}
	plain, err := a.aead.Open(nil, raw[:a.aead.NonceSize()], raw[a.aead.NonceSize():], []byte(purpose))
	if err != nil {
		return errors.New("cookie failed authentication")
	}
	return json.Unmarshal(plain, v)
}

func (s *Server) session(r *http.Request) (identity, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || s.auth == nil {
		return identity{}, false
	}
	var id identity
	if s.auth.open(sessionCookie, c.Value, &id) != nil || id.Name == "" || time.Now().Unix() >= id.Expiry {
		return identity{}, false
	}
	return id, true
}

func setCookie(w http.ResponseWriter, name, value, path string, maxAge int, same http.SameSite) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: true, SameSite: same})
}

// ---- login flow: authorization code + PKCE ----

type loginFlow struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Expiry   int64  `json:"exp"`
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		http.Error(w, "sign-in is not ready", http.StatusServiceUnavailable)
		return
	}
	f := loginFlow{State: randomToken(), Nonce: randomToken(), Verifier: oauth2.GenerateVerifier(), Expiry: time.Now().Add(10 * time.Minute).Unix()}
	sealed, err := s.auth.seal(flowCookie, f)
	if err != nil {
		http.Error(w, "cannot start sign-in", http.StatusInternalServerError)
		return
	}
	// Lax, not Strict: the identity provider redirects back cross-site.
	setCookie(w, flowCookie, sealed, "/auth/", 600, http.SameSiteLaxMode)
	http.Redirect(w, r, s.auth.oauth.AuthCodeURL(f.State, oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)), http.StatusFound)
}

var afterLogin = template.Must(template.New("after").Parse(`<!DOCTYPE html><html><head><meta charset="utf-8">
<meta http-equiv="refresh" content="0;url=/"><title>KubeZilla</title></head>
<body style="font-family:system-ui;background:#0f1115;color:#e7e9ef">Signed in as {{.}} — <a href="/" style="color:#7dd3fc">continue</a>.</body></html>`))

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) {
		setCookie(w, flowCookie, "", "/auth/", -1, http.SameSiteLaxMode)
		http.Error(w, "sign-in failed: "+msg+" — try again at /auth/login", code)
	}
	if s.auth == nil {
		fail(http.StatusServiceUnavailable, "sign-in is not ready")
		return
	}
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		fail(http.StatusUnauthorized, "the identity provider returned "+e)
		return
	}
	c, err := r.Cookie(flowCookie)
	var f loginFlow
	if err != nil || s.auth.open(flowCookie, c.Value, &f) != nil || time.Now().Unix() >= f.Expiry {
		fail(http.StatusBadRequest, "the sign-in attempt expired")
		return
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(f.State)) != 1 {
		fail(http.StatusBadRequest, "state mismatch")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	tok, err := s.auth.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		fail(http.StatusUnauthorized, "code exchange failed")
		log.Printf("dashboard: OIDC code exchange: %v", err)
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		fail(http.StatusUnauthorized, "no id_token in the token response")
		return
	}
	idt, err := s.auth.verifier.Verify(ctx, rawID)
	if err != nil {
		fail(http.StatusUnauthorized, "invalid ID token")
		log.Printf("dashboard: OIDC ID token: %v", err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(f.Nonce)) != 1 {
		fail(http.StatusUnauthorized, "nonce mismatch")
		return
	}
	id, err := s.auth.identityFrom(idt)
	if err != nil {
		fail(http.StatusForbidden, err.Error())
		return
	}
	exp := time.Now().Add(s.auth.cfg.SessionTTL)
	id.Expiry = exp.Unix()
	sealed, err := s.auth.seal(sessionCookie, id)
	if err != nil || len(sealed) > maxCookieLen {
		fail(http.StatusForbidden, "the ID token carries too many groups for a session cookie; narrow the groups claim")
		return
	}
	setCookie(w, flowCookie, "", "/auth/", -1, http.SameSiteLaxMode)
	setCookie(w, sessionCookie, sealed, "/", int(s.auth.cfg.SessionTTL.Seconds()), http.SameSiteStrictMode)
	s.audit.recordAs(id.Name, "SignIn", strings.Join(id.Groups, ","), nil)
	// A same-origin page hop, so the browser sends the SameSite=Strict cookie
	// on the next request (it would not after a cross-site redirect chain).
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = afterLogin.Execute(w, id.Name)
}

// identityFrom maps ID-token claims to a Kubernetes user and groups.
func (a *authenticator) identityFrom(idt *oidc.IDToken) (identity, error) {
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return identity{}, errors.New("unreadable claims")
	}
	name, _ := claims[a.cfg.UsernameClaim].(string)
	if name == "" {
		return identity{}, fmt.Errorf("the ID token has no %q claim", a.cfg.UsernameClaim)
	}
	if a.cfg.UsernameClaim == "email" {
		if v, ok := claims["email_verified"].(bool); ok && !v {
			return identity{}, errors.New("the email address is not verified")
		}
	}
	var groups []string
	switch g := claims[a.cfg.GroupsClaim].(type) {
	case string:
		groups = []string{g}
	case []any:
		for _, v := range g {
			if s, ok := v.(string); ok {
				groups = append(groups, s)
			}
		}
	}
	id := identity{Name: a.cfg.UsernamePrefix + name}
	for _, g := range groups {
		if g = a.cfg.GroupsPrefix + g; g != "" {
			id.Groups = append(id.Groups, g)
		}
	}
	// Never impersonate Kubernetes' reserved identities (system:masters is
	// cluster-admin): an identity provider must not be able to grant them.
	if strings.HasPrefix(id.Name, "system:") {
		return identity{}, errors.New("reserved user name")
	}
	kept := id.Groups[:0]
	for _, g := range id.Groups {
		if !strings.HasPrefix(g, "system:") {
			kept = append(kept, g)
		}
	}
	id.Groups = kept
	return id, nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if id, ok := s.session(r); ok {
		s.audit.recordAs(id.Name, "SignOut", "", nil)
	}
	setCookie(w, sessionCookie, "", "/", -1, http.SameSiteStrictMode)
	writeJSON(w, map[string]string{"result": "signed out"})
}

// requireLogin gates everything behind a session in OIDC mode and binds the
// request to the user's impersonating clients.
func (s *Server) requireLogin(next http.Handler) http.Handler {
	if s.opts.OIDC == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/healthz" || strings.HasPrefix(p, "/auth/") {
			next.ServeHTTP(w, r)
			return
		}
		if s.auth == nil {
			http.Error(w, "sign-in is not ready", http.StatusServiceUnavailable)
			return
		}
		id, ok := s.session(r)
		if !ok {
			if strings.HasPrefix(p, "/api/") {
				writeErr(w, http.StatusUnauthorized, errors.New("sign in required"))
				return
			}
			http.Redirect(w, r, "/auth/login", http.StatusFound)
			return
		}
		// Model settings are shared by every user and can point the server
		// at arbitrary URLs: the operator sets them (Helm values / env).
		if r.Method == http.MethodPost && (p == "/api/llm/settings" || p == "/api/llm/models") {
			writeErr(w, http.StatusForbidden, errors.New("model settings are managed by the operator on a shared dashboard"))
			return
		}
		kc, err := s.users.get(s.cur.Load().clients, id.Name, id.Groups)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		ctx := context.WithValue(context.WithValue(r.Context(), userKey{}, id), clientsKey{}, kc)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
