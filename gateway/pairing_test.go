package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestPairedOAuthRequiresOwnerAndPKCE(t *testing.T) {
	now := time.Now()
	const origin = "https://agentdock.example.ts.net"
	const callback = "http://127.0.0.1:18884/callback"
	const ownerCode = "local-owner-code"
	const verifier = "long-pkce-code-verifier-with-more-than-forty-three-characters"
	digest := sha256.Sum256([]byte(ownerCode))
	path := filepath.Join(t.TempDir(), "pairing.json")
	statePath := filepath.Join(filepath.Dir(path), "grants.json")
	raw, _ := json.Marshal(pairingFile{Digest: base64.RawURLEncoding.EncodeToString(digest[:]), Expires: now.Add(time.Minute).Unix()})
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	clients := map[string]pairedClient{"test": {RedirectURIs: []string{callback}, Packages: []string{"com.kakao.talk"}}}
	oidc, err := newPairing(origin, path, statePath, clients, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { oidc.close() })
	var browserOrigin, browserSite string
	serve := func(method, p string, data url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, origin+p, strings.NewReader(data.Encode()))
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if p == "/oauth/authorize" {
				r.Header.Set("Origin", browserOrigin)
				r.Header.Set("Sec-Fetch-Site", browserSite)
			}
		}
		w := httptest.NewRecorder()
		oidc.withMCP(http.NotFoundHandler()).ServeHTTP(w, r)
		return w
	}
	challenge := sha256.Sum256([]byte(verifier))
	query := url.Values{
		"client_id": {"test"}, "redirect_uri": {callback}, "response_type": {"code"},
		"state": {"example-state"}, "scope": {notificationScope}, "resource": {origin + "/mcp"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
	query.Set("redirect_uri", callback+"/different")
	if w := serve(http.MethodGet, "/oauth/authorize?"+query.Encode(), nil); w.Code != 400 || w.Header().Get("Location") != "" {
		t.Fatal("unregistered redirect was accepted")
	}
	query.Set("redirect_uri", callback)
	for _, tc := range []struct{ field, bad, reason string }{
		{"client_id", "unregistered", "client_id"},
		{"scope", "notifications:write", "scope"},
		{"resource", origin + "/other", "resource"},
		{"code_challenge_method", "plain", "code_challenge_method"},
		{"state", strings.Repeat("X", 4097), "state"},
	} {
		original := query.Get(tc.field)
		query.Set(tc.field, tc.bad)
		w := serve(http.MethodGet, "/oauth/authorize?"+query.Encode(), nil)
		if w.Code != 400 || w.Header().Get("Location") != "" ||
			!strings.Contains(w.Body.String(), "Invalid AgentDock authorization request: "+tc.reason) ||
			strings.Contains(w.Body.String(), tc.bad) {
			t.Fatalf("%s did not produce a safe field-specific error: %d %q", tc.field, w.Code, w.Body.String())
		}
		query.Set(tc.field, original)
	}
	query.Set("scope", "  "+notificationScope+" offline_access  ")
	query.Set("state", strings.Repeat("X", 900))
	res := serve(http.MethodGet, "/oauth/authorize?"+query.Encode(), nil)
	if csp := res.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' http://127.0.0.1:18884;") {
		t.Fatalf("consent does not allow the exact registered callback origin: %q", csp)
	}
	s := regexp.MustCompile(`name="ticket" value="([^"]+)"`).FindStringSubmatch(res.Body.String())
	if res.Code != 200 || len(s) != 2 {
		t.Fatalf("missing consent ticket: %d", res.Code)
	}
	form := url.Values{"ticket": {s[1]}, "pairing_code": {"wrong"}}
	if w := serve(http.MethodPost, "/oauth/authorize", form); w.Code != 401 {
		t.Fatalf("wrong owner code returned %d", w.Code)
	}
	form.Set("pairing_code", ownerCode)
	browserOrigin, browserSite = "null", "cross-site"
	if w := serve(http.MethodPost, "/oauth/authorize", form); w.Code != 400 {
		t.Fatal("cross-site pairing submission was accepted")
	}
	browserSite = "same-origin"
	res = serve(http.MethodPost, "/oauth/authorize", form)
	location, err := url.Parse(res.Header().Get("Location"))
	if err != nil || res.Code != 303 || location.Query().Get("state") != query.Get("state") || location.Query().Get("iss") != origin {
		t.Fatal("owner approval did not produce the expected callback")
	}
	if w := serve(http.MethodPost, "/oauth/authorize", form); w.Code != 401 {
		t.Fatal("owner code can be reused")
	}
	tokenForm := url.Values{
		"grant_type": {"authorization_code"}, "client_id": {"test"}, "redirect_uri": {callback},
		"code": {location.Query().Get("code")}, "code_verifier": {strings.Repeat("x", 48)}, "resource": {origin + "/mcp"},
	}
	if w := serve(http.MethodPost, "/oauth/token", tokenForm); w.Code != 400 {
		t.Fatal("wrong PKCE verifier was accepted")
	}
	tokenForm.Set("code_verifier", verifier)
	res = serve(http.MethodPost, "/oauth/token", tokenForm)
	var token map[string]any
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &token) != nil {
		t.Fatalf("valid exchange returned %d", res.Code)
	}
	bearer, _ := token["access_token"].(string)
	refresh, _ := token["refresh_token"].(string)
	if bearer == "" || refresh == "" || token["scope"] != notificationScope+" offline_access" ||
		res.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invalid token response")
	}
	info, _ := oidc.introspect(t.Context(), bearer)
	granted := edgeConfig{Issuer: origin, Resource: origin + "/mcp", Grants: oidc.grants()}
	grant, status := granted.authorize(info, now)
	if status != 200 || !grant.allows("com.kakao.talk") || grant.allows("com.android.vending") {
		t.Fatal("incorrect access grant")
	}
	if w := serve(http.MethodPost, "/oauth/token", tokenForm); w.Code != 400 {
		t.Fatal("authorization code can be replayed")
	}
	restart := func() {
		t.Helper()
		oidc.close()
		oidc, err = newPairing(origin, path, statePath, clients, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
	}
	restart()
	if info, _ := oidc.introspect(t.Context(), bearer); !info.Active {
		t.Fatal("unexpired bearer token was lost on restart")
	}
	now = now.Add(time.Hour)
	if info, _ := oidc.introspect(t.Context(), bearer); info.Active {
		t.Fatal("expired bearer token still active")
	}
	refreshForm := url.Values{"grant_type": {"refresh_token"}, "client_id": {"wrong"}, "refresh_token": {refresh}}
	if w := serve(http.MethodPost, "/oauth/token", refreshForm); w.Code != 400 {
		t.Fatal("refresh accepted a different client ID")
	}
	refreshForm.Set("client_id", "test")
	refreshForm.Set("scope", "notifications:write")
	if w := serve(http.MethodPost, "/oauth/token", refreshForm); w.Code != 400 {
		t.Fatal("refresh allowed wider scope")
	}
	refreshForm.Del("scope")
	res = serve(http.MethodPost, "/oauth/token", refreshForm)
	token = nil
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &token) != nil {
		t.Fatalf("refresh after restart and access expiry returned %d", res.Code)
	}
	nextBearer, _ := token["access_token"].(string)
	nextRefresh, _ := token["refresh_token"].(string)
	if nextBearer == "" || nextBearer == bearer || nextRefresh == "" || nextRefresh == refresh {
		t.Fatal("tokens did not rotate")
	}
	reads := 0
	mcpHandler := newEdgeHandler(granted, oidc.introspect, func(_ context.Context, pkg string, limit int) ([]notificationPreview, error) {
		if pkg != "com.kakao.talk" || limit != 1 {
			t.Errorf("unexpected notification read for %q with limit %d", pkg, limit)
		}
		reads++
		return []notificationPreview{{Package: pkg, Text: "fixture preview"}}, nil
	}, func(_ context.Context, pkg string, _ int) ([]notificationPreview, error) {
		if pkg != "com.kakao.talk" {
			t.Errorf("history reader received an app outside the client grant: %q", pkg)
		}
		return []notificationPreview{{Package: pkg, Text: "saved fixture preview"}}, nil
	}, func() time.Time { return now })
	call := func(access, tool, pkg string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": map[string]any{"package": pkg, "limit": 1}}})
		req := httptest.NewRequest(http.MethodPost, origin+"/mcp", strings.NewReader(
			string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		req.Header.Set("Authorization", "Bearer "+access)
		result := httptest.NewRecorder()
		oidc.withMCP(mcpHandler).ServeHTTP(result, req)
		return result
	}
	if first := call(nextBearer, notificationTool, "com.kakao.talk"); first.Code != http.StatusOK || reads != 1 ||
		!strings.Contains(first.Body.String(), "fixture preview") {
		t.Fatalf("first notification call after refresh failed, status=%d, reads=%d", first.Code, reads)
	}
	if stale := call(bearer, notificationTool, "com.kakao.talk"); stale.Code != http.StatusUnauthorized || reads != 1 {
		t.Fatal("expired token reached the notification reader")
	}
	if history := call(nextBearer, notificationHistoryTool, "com.kakao.talk"); history.Code != http.StatusOK ||
		!strings.Contains(history.Body.String(), "saved fixture preview") {
		t.Fatal("paired client could not read the approved app's history")
	}
	if denied := call(nextBearer, notificationHistoryTool, "com.android.vending"); denied.Code != http.StatusOK ||
		!strings.Contains(denied.Body.String(), "this client has no notification grant") {
		t.Fatal("history did not enforce the paired client's package grant")
	}
	saved, err := os.ReadFile(statePath)
	if err != nil || strings.Contains(string(saved), nextBearer) || strings.Contains(string(saved), nextRefresh) {
		t.Fatal("durable store must contain only token digests")
	}
	restart()
	if w := serve(http.MethodPost, "/oauth/token", refreshForm); w.Code != 400 {
		t.Fatal("previous refresh token can be replayed")
	}
	if info, _ := oidc.introspect(t.Context(), nextBearer); info.Active {
		t.Fatal("replaying the previous refresh token did not revoke its grant")
	}
	refreshForm.Set("refresh_token", nextRefresh)
	if w := serve(http.MethodPost, "/oauth/token", refreshForm); w.Code != 400 {
		t.Fatal("revoked refresh token was accepted")
	}
}

func TestPairedSessionRevocationAndExpiry(t *testing.T) {
	const origin = "https://agentdock.example.ts.net"
	const callback = "http://127.0.0.1:18884/callback"
	const verifier = "long-pkce-code-verifier-with-more-than-forty-three-characters"
	now := time.Now()
	dir := t.TempDir()
	path := filepath.Join(dir, "pairing.json")
	store := filepath.Join(dir, "grants.json")
	clients := map[string]pairedClient{"test": {RedirectURIs: []string{callback}, Packages: []string{"com.kakao.talk"}}}
	open := func() *pairingIssuer {
		t.Helper()
		issuer, err := newPairing(origin, path, store, clients, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return issuer
	}
	issuer := open()
	defer func() { issuer.close() }()
	issue := func() pairedTokens {
		t.Helper()
		value, key, err := newOAuthSecret()
		if err != nil {
			t.Fatal(err)
		}
		challenge := sha256.Sum256([]byte(verifier))
		issuer.codes[key] = authorizationTicket{Client: "test", Redirect: callback, Scope: notificationScope,
			Challenge: rawURL64.EncodeToString(challenge[:]), Expires: now.Add(time.Minute).Unix()}
		tokens, err := issuer.exchange(url.Values{
			"code": {value}, "client_id": {"test"}, "redirect_uri": {callback}, "code_verifier": {verifier},
		})
		if err != nil || tokens.Refresh == "" {
			t.Fatal("pairing without offline_access did not establish a refresh grant")
		}
		return tokens
	}
	refresh := func(tokens pairedTokens) error {
		t.Helper()
		_, err := issuer.refresh(url.Values{"client_id": {"test"}, "refresh_token": {tokens.Refresh}})
		return err
	}

	tokens := issue()
	if err := os.WriteFile(store+".revoke", []byte("6ad89df3-9408-411b-89bf-74bcf1158219"), 0600); err != nil {
		t.Fatal(err)
	}
	if info, _ := issuer.introspect(t.Context(), tokens.Access); info.Active || refresh(tokens) == nil {
		t.Fatal("owner revocation left credentials active")
	}
	issuer.close()
	issuer = open()
	if refresh(tokens) == nil {
		t.Fatal("restart restored an owner-revoked grant")
	}
	tokens = issue()
	now = now.Add(refreshLifetime)
	if refresh(tokens) == nil {
		t.Fatal("refresh grant survived its 30-day limit")
	}
	tokens = issue()
	issuer.close()
	clients["test"] = pairedClient{RedirectURIs: []string{callback}, Packages: []string{"com.kakao.talk", "com.android.vending"}}
	issuer = open()
	if info, _ := issuer.introspect(t.Context(), tokens.Access); info.Active || refresh(tokens) == nil {
		t.Fatal("changing a client's package grant reused older credentials")
	}
}
