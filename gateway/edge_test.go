package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestEdgeScopesAndAgentGrants(t *testing.T) {
	now := time.Unix(1800000000, 0)
	cfg := edgeConfig{
		Resource: "https://dock.example/mcp",
		Issuer:   "https://id.example",
		Grants: map[string]agentGrant{
			"muse-client":    {Subject: "owner", Packages: []string{"com.kakao.talk"}},
			"another-client": {Subject: "owner", Packages: []string{"org.example.chat"}},
		},
	}
	valid := tokenInfo{Active: true, Issuer: cfg.Issuer, Audience: []string{cfg.Resource},
		Expires: now.Unix() + 60, Scope: notificationScope, ClientID: "muse-client", Subject: "owner"}
	for _, c := range []struct {
		name string
		edit func(*tokenInfo)
		want int
	}{
		{"valid", func(*tokenInfo) {}, http.StatusOK},
		{"inactive", func(i *tokenInfo) { i.Active = false }, http.StatusUnauthorized},
		{"expired", func(i *tokenInfo) { i.Expires = now.Unix() }, http.StatusUnauthorized},
		{"wrong audience", func(i *tokenInfo) { i.Audience = []string{"https://other.example/mcp"} }, http.StatusUnauthorized},
		{"wrong issuer", func(i *tokenInfo) { i.Issuer = "https://other.example" }, http.StatusUnauthorized},
		{"wrong owner", func(i *tokenInfo) { i.Subject = "different-owner" }, http.StatusForbidden},
		{"unexpected client", func(i *tokenInfo) { i.ClientID = "third-agent" }, http.StatusForbidden},
		{"missing scope", func(i *tokenInfo) { i.Scope = "status:read" }, http.StatusForbidden},
	} {
		t.Run(c.name, func(t *testing.T) {
			info := valid
			c.edit(&info)
			_, code := cfg.authorize(info, now)
			if code != c.want {
				t.Fatalf("got %d want %d", code, c.want)
			}
		})
	}
	grant, _ := cfg.authorize(valid, now)
	if !grant.allows("com.kakao.talk") || grant.allows("org.example.chat") {
		t.Fatal("an agent could access another agent's notification source")
	}
}

func TestEdgeDiscoveryAndIntrospectionFailure(t *testing.T) {
	cfg := edgeConfig{Resource: "https://dock.example/mcp", Issuer: "https://id.example"}
	edge := newEdgeHandler(cfg, func(context.Context, string) (tokenInfo, error) {
		return tokenInfo{}, errors.New("IdP unavailable")
	}, nil, nil, time.Now)
	meta := httptest.NewRecorder()
	edge.ServeHTTP(meta, httptest.NewRequest("GET", "https://dock.example/.well-known/oauth-protected-resource/mcp", nil))
	var document map[string]any
	if meta.Code != 200 || json.Unmarshal(meta.Body.Bytes(), &document) != nil || document["resource"] != cfg.Resource {
		t.Fatalf("invalid protected resource metadata: %s", meta.Body.String())
	}
	request := httptest.NewRequest("POST", "https://dock.example/mcp", nil)
	rec := httptest.NewRecorder()
	edge.ServeHTTP(rec, request)
	if rec.Code != 401 || !strings.Contains(rec.Header().Get("WWW-Authenticate"), "resource_metadata") {
		t.Fatalf("missing OAuth challenge: %d %v", rec.Code, rec.Header())
	}
	request.Header.Set("Authorization", "Bearer supplied-token")
	rec = httptest.NewRecorder()
	edge.ServeHTTP(rec, request)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("introspection failure did not fail closed: %d", rec.Code)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEdgeRoutesDifferentAgentsThroughPrivateMCP(t *testing.T) {
	input, androidWriter := io.Pipe()
	androidReader, output := io.Pipe()
	t.Cleanup(func() {
		input.Close()
		output.Close()
		androidReader.Close()
		androidWriter.Close()
	})
	var mu sync.Mutex
	calls := []string{}
	go func() {
		decoder := json.NewDecoder(androidReader)
		encoder := json.NewEncoder(androidWriter)
		for {
			var request bridgeRequest
			if decoder.Decode(&request) != nil {
				return
			}
			mu.Lock()
			calls = append(calls, request.Package)
			mu.Unlock()
			if encoder.Encode(bridgeReply{Notifications: []notificationPreview{
				{Package: request.Package, Text: "A notification from " + request.Package},
			}}) != nil {
				return
			}
		}
	}()
	phone := httptest.NewServer(gatewayHandler(newPipeBridge(input, output), testToken))
	defer phone.Close()
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, ok := r.BasicAuth()
		if !ok || id != "edge-service" || secret != "test-secret" || r.ParseForm() != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		clientID := r.Form.Get("token")
		info := tokenInfo{Active: true, Issuer: "https://id.example",
			Audience: audiences{"https://dock.example/mcp"}, Expires: time.Now().Add(time.Hour).Unix(),
			Scope: notificationScope, Subject: "owner", ClientID: clientID}
		json.NewEncoder(w).Encode(info)
	}))
	defer issuer.Close()
	cfg := edgeConfig{Resource: "https://dock.example/mcp", Issuer: "https://id.example",
		Grants: map[string]agentGrant{
			"first-agent":  {Subject: "owner", Packages: []string{"com.kakao.talk"}},
			"second-agent": {Subject: "owner", Packages: []string{"org.example.chat"}},
		}}
	edge := httptest.NewTLSServer(newEdgeHandler(cfg,
		newIntrospectionRequest(issuer.Client(), issuer.URL, "edge-service", "test-secret"),
		localNotificationReader(phone.URL+"/mcp", testToken), nil, time.Now))
	defer edge.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, tc := range []struct {
		agent, pkg string
		denied     bool
	}{
		{"first-agent", "com.kakao.talk", false},
		{"second-agent", "org.example.chat", false},
		{"first-agent", "org.example.chat", true},
	} {
		client := mcp.NewClient(&mcp.Implementation{Name: "integration-test", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: edge.URL + "/mcp",
			HTTPClient: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				r = r.Clone(r.Context())
				r.Header.Set("Authorization", "Bearer "+tc.agent)
				return edge.Client().Transport.RoundTrip(r)
			})},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := session.ListTools(ctx, nil)
		if err != nil || len(catalog.Tools) != 1 || catalog.Tools[0].Name != notificationTool {
			t.Fatalf("edge exposed tools outside notification catalog: %+v, %v", catalog, err)
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: notificationTool, Arguments: notificationInput{Package: tc.pkg}})
		session.Close()
		if err != nil || result.IsError != tc.denied {
			t.Fatalf("%s / %s: %+v, %v", tc.agent, tc.pkg, result, err)
		}
		if !tc.denied {
			data, err := json.Marshal(result.StructuredContent)
			if err != nil || !strings.Contains(string(data), "A notification from "+tc.pkg) {
				t.Fatalf("notification did not cross the full tool route: %s", data)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != "com.kakao.talk" || calls[1] != "org.example.chat" {
		t.Fatalf("unapproved call reached the private phone route: %v", calls)
	}
}
