package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	pairingLifetime = 5 * time.Minute
	codeLifetime    = 90 * time.Second
	tokenLifetime   = 30 * time.Minute
	offlineScope    = "offline_access"
)

var pkceVerifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
var rawURL64 = base64.RawURLEncoding
var callbackAuthority = regexp.MustCompile(`^[A-Za-z0-9.:\[\]-]+$`)

type pairedClient struct {
	RedirectURIs []string `json:"redirect_uris"`
	Packages     []string `json:"packages"`
}

type pairingFile struct {
	Digest  string `json:"digest"`
	Expires int64  `json:"expires"`
}

type authorizationTicket struct {
	Client    string
	Redirect  string
	State     string
	Challenge string
	Scope     string
	Expires   int64
}

type pairingIssuer struct {
	origin       string
	path         string
	clients      map[string]pairedClient
	now          func() time.Time
	macKey       [32]byte
	storePath    string
	storeLock    *os.File
	grantDigests map[string]tokenDigest

	mu       sync.Mutex
	used     map[[32]byte]int64
	codes    map[[32]byte]authorizationTicket
	epoch    string
	sessions []pairedSession
}

func validPairedRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 512 || u.User != nil || u.Hostname() == "" ||
		!callbackAuthority.MatchString(u.Host) || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "*") {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	return u.Scheme == "http" && u.Port() != "" && net.ParseIP(u.Hostname()).IsLoopback()
}

func validatePairedClients(clients map[string]pairedClient) error {
	if len(clients) == 0 || len(clients) > 20 {
		return errors.New("pairing requires one to twenty registered clients")
	}
	for id, client := range clients {
		if strings.TrimSpace(id) != id || id == "" || len(id) > 80 ||
			len(client.RedirectURIs) == 0 || len(client.Packages) == 0 {
			return errors.New("each paired client requires an ID, redirect URI and app grant")
		}
		for _, target := range client.RedirectURIs {
			if !validPairedRedirect(target) {
				return errors.New("invalid pairing callback")
			}
		}
		for _, pkg := range client.Packages {
			if _, err := (notificationInput{Package: pkg}).limit(); err != nil {
				return err
			}
		}
	}
	return nil
}

func newPairing(origin, path, storePath string, clients map[string]pairedClient, now func() time.Time) (*pairingIssuer, error) {
	if err := validatePairedClients(clients); err != nil {
		return nil, err
	}
	p := &pairingIssuer{origin: origin, path: path, clients: clients, now: now, storePath: storePath,
		used: make(map[[32]byte]int64), codes: make(map[[32]byte]authorizationTicket),
		grantDigests: make(map[string]tokenDigest, len(clients))}
	if _, err := rand.Read(p.macKey[:]); err != nil {
		return nil, err
	}
	for id, client := range clients {
		p.grantDigests[id] = clientGrantDigest(client)
	}
	lock, err := openSessionStore(storePath)
	if err != nil {
		return nil, err
	}
	p.storeLock = lock
	p.epoch, err = readSessionEpoch(storePath)
	if err == nil {
		err = p.loadSessions()
	}
	if err != nil {
		p.close()
		return nil, err
	}
	return p, nil
}

func (p *pairingIssuer) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = p.storeLock.Close()
	p.storeLock = nil
}

func (p *pairingIssuer) grants() map[string]agentGrant {
	grants := make(map[string]agentGrant, len(p.clients))
	for id, client := range p.clients {
		grants[id] = agentGrant{Subject: "device-owner", Packages: client.Packages}
	}
	return grants
}

func (p *pairingIssuer) sign(payload string) string {
	h := hmac.New(sha256.New, p.macKey[:])
	_, _ = io.WriteString(h, payload)
	return rawURL64.EncodeToString(h.Sum(nil))
}

func (p *pairingIssuer) readTicket(value string) (authorizationTicket, bool) {
	var ticket authorizationTicket
	body, mac, ok := strings.Cut(value, ".")
	if !ok || !hmac.Equal([]byte(mac), []byte(p.sign(body))) {
		return ticket, false
	}
	raw, err := rawURL64.DecodeString(body)
	if err != nil || json.Unmarshal(raw, &ticket) != nil {
		return ticket, false
	}
	return ticket, ticket.Expires > p.now().Unix()
}

func newOAuthSecret() (string, [32]byte, error) {
	var random [32]byte
	_, err := rand.Read(random[:])
	value := rawURL64.EncodeToString(random[:])
	return value, sha256.Sum256([]byte(value)), err
}

func (p *pairingIssuer) prune(now int64) {
	for key, expires := range p.used {
		if expires <= now {
			delete(p.used, key)
		}
	}
	for key, code := range p.codes {
		if code.Expires <= now {
			delete(p.codes, key)
		}
	}
}

func (p *pairingIssuer) approve(ticket authorizationTicket, value string) (string, bool) {
	digest := sha256.Sum256([]byte(value))
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.prune(now.Unix())
	if _, used := p.used[digest]; used || len(p.codes) >= 32 || ticket.Expires <= now.Unix() || p.checkRevocation() != nil {
		return "", false
	}
	var pairing pairingFile
	raw, err := os.ReadFile(p.path)
	if err != nil || len(raw) > 512 || json.Unmarshal(raw, &pairing) != nil ||
		pairing.Expires <= now.Unix() || pairing.Expires > now.Add(pairingLifetime+time.Second).Unix() ||
		!hmac.Equal([]byte(pairing.Digest), []byte(rawURL64.EncodeToString(digest[:]))) {
		return "", false
	}
	code, key, err := newOAuthSecret()
	if err != nil {
		return "", false
	}
	p.used[digest] = pairing.Expires
	ticket.Expires = now.Add(codeLifetime).Unix()
	p.codes[key] = ticket
	return code, true
}

type pairedTokens struct {
	Access    string `json:"access_token"`
	Refresh   string `json:"refresh_token"`
	Type      string `json:"token_type"`
	ExpiresIn int64  `json:"expires_in"`
	Scope     string `json:"scope"`
}

var errInvalidGrant = errors.New("invalid pairing grant")
var errInvalidScope = errors.New("invalid pairing scope")

func (p *pairingIssuer) exchange(form url.Values) (pairedTokens, error) {
	verifier := form.Get("code_verifier")
	if !pkceVerifier.MatchString(verifier) {
		return pairedTokens{}, errInvalidGrant
	}
	digest := sha256.Sum256([]byte(verifier))
	key := sha256.Sum256([]byte(form.Get("code")))
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.prune(now.Unix())
	if err := p.checkRevocation(); err != nil {
		return pairedTokens{}, err
	}
	code, ok := p.codes[key]
	if !ok || code.Client != form.Get("client_id") || code.Redirect != form.Get("redirect_uri") ||
		!hmac.Equal([]byte(code.Challenge), []byte(rawURL64.EncodeToString(digest[:]))) {
		return pairedTokens{}, errInvalidGrant
	}
	sessions := slices.DeleteFunc(slices.Clone(p.sessions), func(s pairedSession) bool { return s.Expires <= now.Unix() })
	if len(sessions) >= maxSessions {
		return pairedTokens{}, errors.New("pairing session limit reached")
	}
	session := pairedSession{Client: code.Client, Grant: p.grantDigests[code.Client], Scope: code.Scope,
		Expires: now.Add(refreshLifetime).Unix()}
	result, err := session.issue(now.Unix())
	if err != nil {
		return pairedTokens{}, err
	}
	if err := p.saveSessions(append(sessions, session)); err != nil {
		return pairedTokens{}, err
	}
	delete(p.codes, key)
	return result, nil
}

func (session *pairedSession) issue(now int64) (pairedTokens, error) {
	access, accessKey, err := newOAuthSecret()
	if err != nil {
		return pairedTokens{}, err
	}
	refresh, refreshKey, err := newOAuthSecret()
	if err != nil {
		return pairedTokens{}, err
	}
	session.Access = tokenDigest(rawURL64.EncodeToString(accessKey[:]))
	session.Refresh = tokenDigest(rawURL64.EncodeToString(refreshKey[:]))
	session.AccessExpires = min(now+int64(tokenLifetime/time.Second), session.Expires)
	return pairedTokens{Access: access, Refresh: refresh, Type: "Bearer",
		ExpiresIn: session.AccessExpires - now, Scope: session.Scope}, nil
}

func (p *pairingIssuer) refresh(form url.Values) (pairedTokens, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.checkRevocation(); err != nil {
		return pairedTokens{}, err
	}
	now := p.now().Unix()
	digest := digestToken(form.Get("refresh_token"))
	client := form.Get("client_id")
	for i, session := range p.sessions {
		if session.Client != client || session.Expires <= now {
			continue
		}
		if slices.Contains(session.Spent, digest) {
			sessions := slices.Delete(slices.Clone(p.sessions), i, i+1)
			if err := p.saveSessions(sessions); err != nil {
				return pairedTokens{}, err
			}
			log.Printf("On-device OAuth: pairing revoked after refresh reuse for %q", client)
			return pairedTokens{}, errInvalidGrant
		}
		if session.Refresh != digest {
			continue
		}
		scope := session.Scope
		if request := form.Get("scope"); request != "" {
			var allowed bool
			scope, allowed = pairingScope(request)
			if !allowed || (scope != notificationScope && scope != session.Scope) {
				return pairedTokens{}, errInvalidScope
			}
		}
		if len(session.Spent) >= maxRotations {
			return pairedTokens{}, errInvalidGrant
		}
		session.Spent = append(slices.Clone(session.Spent), digest)
		result, err := session.issue(now)
		if err != nil {
			return pairedTokens{}, err
		}
		sessions := slices.Clone(p.sessions)
		sessions[i] = session
		if err := p.saveSessions(sessions); err != nil {
			return pairedTokens{}, err
		}
		result.Scope = scope
		return result, nil
	}
	return pairedTokens{}, errInvalidGrant
}

func (p *pairingIssuer) introspect(_ context.Context, value string) (tokenInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.checkRevocation(); err != nil {
		return tokenInfo{}, err
	}
	key, now := digestToken(value), p.now().Unix()
	for _, session := range p.sessions {
		if session.Access == key && session.AccessExpires > now && session.Expires > now {
			return tokenInfo{Active: true, Issuer: p.origin, Audience: audiences{p.origin + "/mcp"},
				Expires: session.AccessExpires, Scope: notificationScope, ClientID: session.Client, Subject: "device-owner"}, nil
		}
	}
	return tokenInfo{}, nil
}

func (p *pairingIssuer) correctResource(resource string) bool {
	return resource == "" || resource == p.origin+"/mcp"
}

func singleValues(values url.Values) bool {
	for _, entries := range values {
		if len(entries) != 1 {
			return false
		}
	}
	return true
}

var consentPage = template.Must(template.New("pair").Parse(`<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Pair with AgentDock</title><main><h1>Pair with AgentDock</h1>
<p>Client: <strong>{{.Client}}</strong></p><p>Callback: <code>{{.Redirect}}</code></p>
<p>Allow this client to read notifications from:</p><ul>{{range .Packages}}<li>{{.}}</li>{{end}}</ul>
<p>This includes saved previews for these apps when you enable notification history on Android.</p>
<p>Access can renew for up to 30 days. You can revoke it in AgentDock on Android.</p>
<p>Generate a pairing code in AgentDock on Android and enter it here to approve.</p>
<form action="/oauth/authorize" method="post"><input type="hidden" name="ticket" value="{{.Ticket}}">
<label>Pairing code <input type="text" name="pairing_code" autocomplete="off" autocapitalize="none" maxlength="32" required></label>
<button type="submit">Approve read-only access</button></form></main></html>`))

func (p *pairingIssuer) authorizePage(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	client, known := p.clients[query.Get("client_id")]
	redirect := query.Get("redirect_uri")
	challenge := query.Get("code_challenge")
	bytes, decodeErr := rawURL64.Strict().DecodeString(challenge)
	scope, scopeOK := pairingScope(query.Get("scope"))
	var invalid string
	switch {
	case err != nil || !singleValues(query):
		invalid = "duplicate or malformed parameters"
	case !known:
		invalid = "client_id"
	case !containsExact(client.RedirectURIs, redirect):
		invalid = "redirect_uri"
	case query.Get("response_type") != "code":
		invalid = "response_type"
	case !scopeOK:
		invalid = "scope"
	case !p.correctResource(query.Get("resource")):
		invalid = "resource"
	case query.Get("code_challenge_method") != "S256":
		invalid = "code_challenge_method"
	case decodeErr != nil || len(bytes) != sha256.Size:
		invalid = "code_challenge"
	case len(query.Get("state")) > 4096:
		invalid = "state"
	}
	if invalid != "" {
		log.Printf("On-device OAuth: authorization rejected: %s", invalid)
		http.Error(w, "Invalid AgentDock authorization request: "+invalid, http.StatusBadRequest)
		return
	}
	t := authorizationTicket{Client: query.Get("client_id"), Redirect: redirect, State: query.Get("state"),
		Challenge: challenge, Scope: scope, Expires: p.now().Add(pairingLifetime).Unix()}
	bits, _ := json.Marshal(t)
	body := rawURL64.EncodeToString(bits)
	callback, _ := url.Parse(redirect)
	callbackOrigin := callback.Scheme + "://" + callback.Host
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; form-action 'self' "+callbackOrigin+"; frame-ancestors 'none'; base-uri 'none'")
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = consentPage.Execute(w, struct {
		Client, Redirect, Ticket string
		Packages                 []string
	}{t.Client, t.Redirect, body + "." + p.sign(body), client.Packages})
}

func containsExact(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func pairingScope(value string) (string, bool) {
	switch strings.Join(strings.Fields(value), " ") {
	case "", notificationScope:
		return notificationScope, true
	case notificationScope + " " + offlineScope, offlineScope + " " + notificationScope:
		return notificationScope + " " + offlineScope, true
	default:
		return "", false
	}
}

func parseOAuthForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	return r.URL.RawQuery == "" && r.ParseForm() == nil && len(r.PostForm) > 0 && singleValues(r.PostForm)
}

func (p *pairingIssuer) authorizePost(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	fetchSite := r.Header.Get("Sec-Fetch-Site")
	// Browsers can redact Origin on same-origin navigational POSTs. Only
	// accept a redacted browser Origin when Fetch Metadata confirms the site.
	sameOrigin := origin == p.origin || origin == "" || (origin == "null" && fetchSite == "same-origin")
	if !sameOrigin || fetchSite == "cross-site" || fetchSite == "same-site" {
		log.Print("On-device OAuth: pairing rejected by origin check")
		http.Error(w, "Invalid AgentDock pairing request", http.StatusBadRequest)
		return
	}
	if !parseOAuthForm(w, r) {
		log.Print("On-device OAuth: pairing rejected by form validation")
		http.Error(w, "Invalid AgentDock pairing request", http.StatusBadRequest)
		return
	}
	ticket, valid := p.readTicket(r.PostForm.Get("ticket"))
	if !valid {
		http.Error(w, "Restart the connection to pair again", http.StatusBadRequest)
		return
	}
	code, ok := p.approve(ticket, strings.TrimSpace(r.PostForm.Get("pairing_code")))
	if !ok {
		http.Error(w, "Pairing code was invalid or expired. Generate a fresh code in AgentDock.", http.StatusUnauthorized)
		return
	}
	target, _ := url.Parse(ticket.Redirect)
	values := target.Query()
	values.Set("code", code)
	values.Set("state", ticket.State)
	values.Set("iss", p.origin)
	target.RawQuery = values.Encode()
	log.Printf("On-device OAuth: pairing approved for %q", ticket.Client)
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
}

func writeOAuthJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (p *pairingIssuer) token(w http.ResponseWriter, r *http.Request) {
	// Record no request body, credentials, headers, or authorization codes.
	log.Print("On-device OAuth: token request received")
	if !parseOAuthForm(w, r) || !p.correctResource(r.PostForm.Get("resource")) ||
		r.PostForm.Get("client_secret") != "" || r.Header.Get("Authorization") != "" {
		writeOAuthJSON(w, 400, map[string]string{"error": "invalid_request"})
		return
	}
	var result pairedTokens
	var err error
	grantType := r.PostForm.Get("grant_type")
	switch grantType {
	case "authorization_code":
		result, err = p.exchange(r.PostForm)
	case "refresh_token":
		result, err = p.refresh(r.PostForm)
	default:
		writeOAuthJSON(w, 400, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	switch {
	case errors.Is(err, errInvalidGrant):
		writeOAuthJSON(w, 400, map[string]string{"error": "invalid_grant"})
		return
	case errors.Is(err, errInvalidScope):
		writeOAuthJSON(w, 400, map[string]string{"error": "invalid_scope"})
		return
	case err != nil:
		log.Print("On-device OAuth: pairing storage unavailable")
		writeOAuthJSON(w, 503, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	log.Printf("On-device OAuth: token issued for %q via %s", r.PostForm.Get("client_id"), grantType)
	writeOAuthJSON(w, 200, result)
}

func (p *pairingIssuer) handler() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeOAuthJSON(w, 200, map[string]any{
			"issuer": p.origin, "authorization_endpoint": p.origin + "/oauth/authorize", "token_endpoint": p.origin + "/oauth/token",
			"scopes_supported": []string{notificationScope, offlineScope}, "response_types_supported": []string{"code"},
			"grant_types_supported": []string{"authorization_code", "refresh_token"}, "token_endpoint_auth_methods_supported": []string{"none"},
			"code_challenge_methods_supported": []string{"S256"}, "authorization_response_iss_parameter_supported": true,
		})
	})
	mux.HandleFunc("GET /oauth/authorize", p.authorizePage)
	mux.HandleFunc("POST /oauth/authorize", p.authorizePost)
	mux.HandleFunc("POST /oauth/token", p.token)
	return mux
}

func (p *pairingIssuer) withMCP(mcp http.Handler) http.Handler {
	oauth := p.handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		match := r.URL.Path == "/oauth/authorize" || r.URL.Path == "/oauth/token" ||
			r.URL.Path == "/.well-known/oauth-authorization-server"
		if !match {
			mcp.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
		oauth.ServeHTTP(w, r)
	})
}

func auditPairedNotifications(read notificationReader) notificationReader {
	return func(ctx context.Context, pkg string, limit int) ([]notificationPreview, error) {
		grant, _ := ctx.Value(grantKey{}).(agentGrant)
		start := time.Now()
		log.Printf("On-device MCP: notification read started client=%q package=%q", grant.clientID, pkg)
		previews, err := read(ctx, pkg, limit)
		elapsed := time.Since(start).Milliseconds()
		if err == nil {
			log.Printf("On-device MCP: notification read finished client=%q package=%q outcome=ok duration_ms=%d previews=%d",
				grant.clientID, pkg, elapsed, len(previews))
			return previews, nil
		}
		outcome := "error"
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			outcome = "deadline"
		case errors.Is(err, context.Canceled):
			outcome = "canceled"
		}
		log.Printf("On-device MCP: notification read finished client=%q package=%q outcome=%s duration_ms=%d",
			grant.clientID, pkg, outcome, elapsed)
		return previews, err
	}
}
