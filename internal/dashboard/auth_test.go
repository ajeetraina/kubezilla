package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ajeetraina/kubezilla/internal/kube"

	jose "github.com/go-jose/go-jose/v4"
	"k8s.io/client-go/rest"
)

// fakeIdP is a minimal OIDC provider: discovery, JWKS, an authorize endpoint
// that approves immediately, and a token endpoint that enforces PKCE.
type fakeIdP struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	claims map[string]any

	mu    sync.Mutex
	codes map[string]authReq
}

type authReq struct{ challenge, nonce, clientID string }

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeIdP{key: key, codes: map[string]authReq{}, claims: map[string]any{
		"email": "alice@example.com", "email_verified": true, "groups": []string{"sre", "system:masters"},
	}}
	mux := http.NewServeMux()
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	iss := p.srv.URL
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": iss, "authorization_endpoint": iss + "/authorize", "token_endpoint": iss + "/token",
			"jwks_uri": iss + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
			"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
			http.Error(w, "PKCE required", http.StatusBadRequest)
			return
		}
		code := randomToken()
		p.mu.Lock()
		p.codes[code] = authReq{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), clientID: q.Get("client_id")}
		p.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.mu.Lock()
		req, ok := p.codes[r.PostForm.Get("code")]
		delete(p.codes, r.PostForm.Get("code"))
		p.mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != req.challenge {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		claims := map[string]any{"iss": iss, "sub": "alice", "aud": req.clientID, "nonce": req.nonce,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}
		for k, v := range p.claims {
			claims[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "id_token": p.sign(t, claims)})
	})
	return p
}

func (p *fakeIdP) sign(t *testing.T, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	s, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fakeAPIServer records the impersonation headers of each request.
type fakeAPIServer struct {
	srv *httptest.Server
	mu  sync.Mutex
	hdr []http.Header
}

func newFakeAPIServer(t *testing.T) *fakeAPIServer {
	a := &fakeAPIServer{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.hdr = append(a.hdr, r.Header.Clone())
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/pods" {
			_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","metadata":{},"items":[]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","code":404}`))
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func oidcServer(t *testing.T) (*Server, *fakeIdP, *fakeAPIServer) {
	t.Helper()
	idp := newFakeIdP(t)
	api := newFakeAPIServer(t)
	base, err := kube.FromConfig(&rest.Config{Host: api.srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	s := New(base, Options{Addr: "0.0.0.0:7878", EnableActions: true, OIDC: &OIDCConfig{
		Issuer: idp.srv.URL, ClientID: "kubezilla", RedirectURL: "https://kz.example.com/auth/callback",
		GroupsPrefix: "", SessionKey: []byte("0123456789abcdef0123456789abcdef"),
	}})
	if err := s.SetupOIDC(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, idp, api
}

func serve(s *Server, req *http.Request) *httptest.ResponseRecorder {
	req.Host = "kz.example.com"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func cookieFrom(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// login runs the whole authorization-code + PKCE flow and returns the session cookie.
func login(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	rec := serve(s, httptest.NewRequest("GET", "/auth/login", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("login: %d", rec.Code)
	}
	flow := cookieFrom(rec, flowCookie)
	if flow == nil || !flow.HttpOnly || !flow.Secure {
		t.Fatalf("flow cookie missing or weak: %+v", flow)
	}
	authURL := rec.Header().Get("Location")
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cb, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || cb.Query().Get("code") == "" {
		t.Fatalf("authorize did not redirect with a code: %s", resp.Header.Get("Location"))
	}
	req := httptest.NewRequest("GET", "/auth/callback?"+cb.RawQuery, nil)
	req.AddCookie(flow)
	rec = serve(s, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body)
	}
	sess := cookieFrom(rec, sessionCookie)
	if sess == nil || !sess.HttpOnly || !sess.Secure || sess.SameSite != http.SameSiteStrictMode {
		t.Fatalf("session cookie missing or weak: %+v", sess)
	}
	return sess
}

func TestOIDCLoginRequired(t *testing.T) {
	s, _, _ := oidcServer(t)
	if rec := serve(s, httptest.NewRequest("GET", "/api/pods", nil)); rec.Code != http.StatusUnauthorized {
		t.Errorf("api without session: %d", rec.Code)
	}
	if rec := serve(s, httptest.NewRequest("GET", "/", nil)); rec.Code != http.StatusFound || rec.Header().Get("Location") != "/auth/login" {
		t.Errorf("page without session: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := serve(s, httptest.NewRequest("GET", "/healthz", nil)); rec.Code != http.StatusOK {
		t.Errorf("healthz: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/api/pods", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: "forged"})
	if rec := serve(s, req); rec.Code != http.StatusUnauthorized {
		t.Errorf("forged cookie: %d", rec.Code)
	}
}

func TestOIDCLoginImpersonates(t *testing.T) {
	s, _, api := oidcServer(t)
	sess := login(t, s)

	req := httptest.NewRequest("GET", "/api/me", nil)
	req.AddCookie(sess)
	rec := serve(s, req)
	var me struct {
		User   string   `json:"user"`
		Groups []string `json:"groups"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	if me.User != "alice@example.com" || len(me.Groups) != 1 || me.Groups[0] != "sre" {
		t.Fatalf("me = %+v (system:masters must be dropped)", me)
	}

	req = httptest.NewRequest("GET", "/api/pods", nil)
	req.AddCookie(sess)
	if rec := serve(s, req); rec.Code != http.StatusOK {
		t.Fatalf("pods: %d %s", rec.Code, rec.Body)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	var seen bool
	for _, h := range api.hdr {
		if h.Get("Impersonate-User") == "alice@example.com" {
			seen = true
			if g := h.Values("Impersonate-Group"); len(g) != 1 || g[0] != "sre" {
				t.Errorf("impersonated groups = %v", g)
			}
		}
	}
	if !seen {
		t.Fatal("no request impersonated the signed-in user")
	}
}

func TestOIDCBlocksSharedSettingsAndTampering(t *testing.T) {
	s, _, _ := oidcServer(t)
	sess := login(t, s)

	req := httptest.NewRequest("POST", "/api/llm/settings", strings.NewReader(`{}`))
	req.Header.Set("X-KubeZilla", "1")
	req.AddCookie(sess)
	if rec := serve(s, req); rec.Code != http.StatusForbidden {
		t.Errorf("model settings on a shared dashboard: %d", rec.Code)
	}

	// Flip one byte of the sealed session: it must stop authenticating.
	raw, _ := base64.RawURLEncoding.DecodeString(sess.Value)
	raw[len(raw)-1] ^= 1
	req = httptest.NewRequest("GET", "/api/me", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: base64.RawURLEncoding.EncodeToString(raw)})
	if rec := serve(s, req); rec.Code != http.StatusUnauthorized {
		t.Errorf("tampered session: %d", rec.Code)
	}

	req = httptest.NewRequest("POST", "/auth/logout", nil)
	req.Header.Set("X-KubeZilla", "1")
	req.AddCookie(sess)
	rec := serve(s, req)
	if c := cookieFrom(rec, sessionCookie); c == nil || c.MaxAge >= 0 {
		t.Errorf("logout did not clear the session: %+v", c)
	}
}

func TestOIDCCallbackRejectsBadState(t *testing.T) {
	s, _, _ := oidcServer(t)
	rec := serve(s, httptest.NewRequest("GET", "/auth/login", nil))
	flow := cookieFrom(rec, flowCookie)
	req := httptest.NewRequest("GET", "/auth/callback?code=x&state=wrong", nil)
	req.AddCookie(flow)
	if rec := serve(s, req); rec.Code != http.StatusBadRequest {
		t.Errorf("bad state: %d", rec.Code)
	}
	// No flow cookie at all (e.g. a login CSRF attempt).
	if rec := serve(s, httptest.NewRequest("GET", "/auth/callback?code=x&state=y", nil)); rec.Code != http.StatusBadRequest {
		t.Errorf("missing flow cookie: %d", rec.Code)
	}
}

func TestOIDCRejectsUnverifiedEmail(t *testing.T) {
	s, idp, _ := oidcServer(t)
	idp.claims["email_verified"] = false
	rec := serve(s, httptest.NewRequest("GET", "/auth/login", nil))
	flow := cookieFrom(rec, flowCookie)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noRedirect.Get(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cb, _ := url.Parse(resp.Header.Get("Location"))
	req := httptest.NewRequest("GET", "/auth/callback?"+cb.RawQuery, nil)
	req.AddCookie(flow)
	if rec := serve(s, req); rec.Code != http.StatusForbidden || cookieFrom(rec, sessionCookie) != nil {
		t.Errorf("unverified email: %d", rec.Code)
	}
}
