package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const notificationScope = "notifications:read"
const resourceMetadataPath = "/.well-known/oauth-protected-resource"

type agentGrant struct {
	Subject  string   `json:"subject"`
	Packages []string `json:"packages"`
	clientID string
}

func (g agentGrant) allows(pkg string) bool { return slices.Contains(g.Packages, pkg) }

type edgeConfig struct {
	Listen        string                `json:"listen"`
	Resource      string                `json:"resource"`
	Issuer        string                `json:"issuer"`
	Introspection string                `json:"introspection_endpoint"`
	TLSCert       string                `json:"tls_cert"`
	TLSKey        string                `json:"tls_key"`
	PhoneEndpoint string                `json:"phone_endpoint"`
	Grants        map[string]agentGrant `json:"grants"`
}

type audiences []string

func (a *audiences) UnmarshalJSON(data []byte) error {
	var many []string
	if err := json.Unmarshal(data, &many); err == nil {
		*a = many
		return nil
	}
	var one string
	if err := json.Unmarshal(data, &one); err != nil {
		return err
	}
	*a = []string{one}
	return nil
}

type tokenInfo struct {
	Active   bool      `json:"active"`
	Issuer   string    `json:"iss"`
	Audience audiences `json:"aud"`
	Expires  int64     `json:"exp"`
	Scope    string    `json:"scope"`
	ClientID string    `json:"client_id"`
	Subject  string    `json:"sub"`
}

func (c edgeConfig) authorize(info tokenInfo, now time.Time) (agentGrant, int) {
	if !info.Active || info.Issuer != c.Issuer || !slices.Contains(info.Audience, c.Resource) ||
		info.Expires <= now.Unix() {
		return agentGrant{}, http.StatusUnauthorized
	}
	grant, ok := c.Grants[info.ClientID]
	if !ok || grant.Subject != info.Subject || !slices.Contains(strings.Fields(info.Scope), notificationScope) {
		return agentGrant{}, http.StatusForbidden
	}
	grant.clientID = info.ClientID
	return grant, http.StatusOK
}

type introspectToken func(context.Context, string) (tokenInfo, error)

type grantKey struct{}

func withNotificationGrant(read notificationReader) notificationReader {
	return func(ctx context.Context, pkg string, limit int) ([]notificationPreview, error) {
		grant, ok := ctx.Value(grantKey{}).(agentGrant)
		if !ok || !grant.allows(pkg) {
			return nil, errors.New("this client has no notification grant for the requested app")
		}
		return read(ctx, pkg, limit)
	}
}

func newEdgeHandler(cfg edgeConfig, introspect introspectToken, read, history notificationReader, now func() time.Time) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "agentdock-notifications", Version: "0.1.0"}, nil)
	addNotificationTool(server, notificationTool, withNotificationGrant(read))
	if history != nil {
		addNotificationTool(server, notificationHistoryTool, withNotificationGrant(history))
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	resource, _ := url.Parse(cfg.Resource)
	discoveryURL := "https://" + resource.Host + resourceMetadataPath + "/mcp"
	mux := http.NewServeMux()
	metadata := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource": cfg.Resource, "resource_name": "AgentDock",
			"authorization_servers":    []string{cfg.Issuer},
			"scopes_supported":         []string{notificationScope},
			"bearer_methods_supported": []string{"header"},
		})
	}
	mux.HandleFunc("GET "+resourceMetadataPath, metadata)
	mux.HandleFunc("GET "+resourceMetadataPath+"/mcp", metadata)
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		auth := r.Header.Values("Authorization")
		challenge := fmt.Sprintf("Bearer resource_metadata=%q, scope=%q", discoveryURL, notificationScope)
		if len(auth) != 1 {
			w.Header().Set("WWW-Authenticate", challenge)
			http.Error(w, "Bearer token required", http.StatusUnauthorized)
			return
		}
		scheme, token, ok := strings.Cut(auth[0], " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" || len(token) > 4096 || strings.ContainsAny(token, " \t\r\n,") {
			w.Header().Set("WWW-Authenticate", challenge+`, error="invalid_token"`)
			http.Error(w, "Invalid bearer token", http.StatusUnauthorized)
			return
		}
		info, err := introspect(r.Context(), token)
		if err != nil {
			http.Error(w, "Authorization service unavailable", http.StatusServiceUnavailable)
			return
		}
		grant, status := cfg.authorize(info, now())
		switch status {
		case http.StatusUnauthorized:
			w.Header().Set("WWW-Authenticate", challenge+`, error="invalid_token"`)
			http.Error(w, "Invalid bearer token", status)
		case http.StatusForbidden:
			w.Header().Set("WWW-Authenticate", challenge+`, error="insufficient_scope"`)
			http.Error(w, "Notification access not granted", status)
		default:
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), grantKey{}, grant)))
		}
	})
	return mux
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func tokenIntrospector(endpoint, clientID, secret string) introspectToken {
	client := &http.Client{Timeout: 4 * time.Second, CheckRedirect: noRedirect}
	return newIntrospectionRequest(client, endpoint, clientID, secret)
}

func newIntrospectionRequest(client *http.Client, endpoint, clientID, secret string) introspectToken {
	return func(ctx context.Context, token string) (tokenInfo, error) {
		form := url.Values{"token": {token}, "token_type_hint": {"access_token"}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return tokenInfo{}, err
		}
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := client.Do(req)
		if err != nil {
			return tokenInfo{}, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return tokenInfo{}, errors.New("issuer introspection failed")
		}
		var info tokenInfo
		raw, err := io.ReadAll(io.LimitReader(resp.Body, (16<<10)+1))
		if err != nil || len(raw) > 16<<10 {
			return tokenInfo{}, errors.New("invalid introspection response")
		}
		err = json.Unmarshal(raw, &info)
		return info, err
	}
}

type localAuthorization string

func (a localAuthorization) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+string(a))
	return http.DefaultTransport.RoundTrip(req)
}

func localNotificationReader(endpoint, token string) notificationReader {
	httpClient := &http.Client{Transport: localAuthorization(token), CheckRedirect: noRedirect}
	client := mcp.NewClient(&mcp.Implementation{Name: "agentdock-edge", Version: "0.1.0"}, nil)
	return func(ctx context.Context, pkg string, limit int) ([]notificationPreview, error) {
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			return nil, errors.New("AgentDock phone connection unavailable")
		}
		defer session.Close()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: notificationTool, Arguments: notificationInput{Package: pkg, Limit: &limit}})
		if err != nil {
			return nil, errors.New("AgentDock phone request failed")
		}
		if result.IsError {
			if len(result.Content) > 0 {
				if text, ok := result.Content[0].(*mcp.TextContent); ok {
					return nil, errors.New(text.Text)
				}
			}
			return nil, errors.New("AgentDock phone could not read notifications")
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			return nil, errors.New("invalid result from AgentDock phone")
		}
		var output notificationOutput
		if json.Unmarshal(data, &output) != nil || output.Package != pkg || output.Notifications == nil {
			return nil, errors.New("invalid result from AgentDock phone")
		}
		return output.Notifications, nil
	}
}

func readEdgeConfig(path string) (edgeConfig, error) {
	file, err := os.Open(path)
	if err != nil {
		return edgeConfig{}, err
	}
	defer file.Close()
	var cfg edgeConfig
	decoder := json.NewDecoder(io.LimitReader(file, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return edgeConfig{}, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return edgeConfig{}, errors.New("expected exactly one edge configuration object")
	}
	if err := cfg.validateAuthorization(); err != nil {
		return edgeConfig{}, err
	}
	phone, err := url.Parse(cfg.PhoneEndpoint)
	if err != nil || phone.Scheme != "http" || phone.User != nil || net.ParseIP(phone.Hostname()) == nil ||
		!net.ParseIP(phone.Hostname()).IsLoopback() || phone.Port() == "" || phone.EscapedPath() != "/mcp" ||
		phone.ForceQuery || phone.RawQuery != "" || phone.Fragment != "" {
		return edgeConfig{}, errors.New("phone_endpoint must be a loopback HTTP /mcp URL with a port")
	}
	if cfg.Listen == "" || cfg.TLSCert == "" || cfg.TLSKey == "" {
		return edgeConfig{}, errors.New("edge requires a listen address, TLS certificate and key")
	}
	return cfg, nil
}

func (cfg edgeConfig) validateAuthorization() error {
	for _, endpoint := range []string{cfg.Resource, cfg.Issuer, cfg.Introspection} {
		u, err := url.Parse(endpoint)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("resource, issuer and introspection endpoint must be HTTPS URLs without credentials, query or fragment")
		}
	}
	remote, _ := url.Parse(cfg.Resource)
	if remote.EscapedPath() != "/mcp" {
		return errors.New("resource must end in /mcp")
	}
	if len(cfg.Grants) == 0 {
		return errors.New("edge requires explicit client grants")
	}
	for id, grant := range cfg.Grants {
		if strings.TrimSpace(id) == "" || strings.TrimSpace(grant.Subject) == "" || len(grant.Packages) == 0 {
			return errors.New("each grant requires a client ID, owner subject and approved packages")
		}
		for _, pkg := range grant.Packages {
			if _, err := (notificationInput{Package: pkg}).limit(); err != nil {
				return err
			}
		}
	}
	return nil
}

func runEdge(path string) error {
	cfg, err := readEdgeConfig(path)
	if err != nil {
		return err
	}
	id := os.Getenv("AGENTDOCK_INTROSPECTION_CLIENT_ID")
	secret := os.Getenv("AGENTDOCK_INTROSPECTION_CLIENT_SECRET")
	phoneToken := os.Getenv("ANDROID_MCP_LOCAL_TOKEN")
	if id == "" || secret == "" || len(phoneToken) < 32 {
		return errors.New("set issuer introspection credentials and the current phone development token")
	}
	server := &http.Server{
		Addr: cfg.Listen, Handler: newEdgeHandler(cfg, tokenIntrospector(cfg.Introspection, id, secret),
			localNotificationReader(cfg.PhoneEndpoint, phoneToken), nil, time.Now),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 12 * time.Second,
		IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8 << 10, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	return server.ListenAndServeTLS(cfg.TLSCert, cfg.TLSKey)
}
