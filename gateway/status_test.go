package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testToken = "fixture-credential-for-http-tests"

type authenticatedClient struct {
	token string
}

func (c authenticatedClient) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+c.token)
	return http.DefaultTransport.RoundTrip(req)
}

func TestPhoneStatusOverMCP(t *testing.T) {
	responses, fixtureWriter := io.Pipe()
	fixtureReader, requests := io.Pipe()
	t.Cleanup(func() {
		responses.Close()
		fixtureWriter.Close()
		fixtureReader.Close()
		requests.Close()
	})
	fixture := make(chan error, 1)
	go func() {
		var message map[string]string
		if err := json.NewDecoder(fixtureReader).Decode(&message); err != nil {
			fixture <- err
			return
		}
		if message["action"] != "phone_status" {
			fixture <- &unexpectedAction{message["action"]}
			return
		}
		_, err := io.WriteString(fixtureWriter, "{\"status\":{\"platform\":\"android\",\"sdk_int\":36,\"model\":\"Fixture Phone\",\"android_release\":\"16\",\"gateway_running\":true,\"app_notifications_enabled\":true,\"interactive\":true,\"device_locked\":false}}\n")
		fixture <- err
	}()
	server := httptest.NewServer(gatewayHandler(newPipeBridge(responses, requests), testToken))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "status-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   server.URL + "/mcp",
		HTTPClient: &http.Client{Transport: authenticatedClient{testToken}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		found = found || tool.Name == "phone_status"
	}
	if !found {
		t.Fatalf("unexpected tool catalog: %+v", list.Tools)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "phone_status"})
	if err != nil || result.IsError {
		t.Fatalf("phone_status failed: %+v, %v", result, err)
	}
	payload, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), "\"model\":\"Fixture Phone\"") || !strings.Contains(string(payload), "\"sdk_int\":36") {
		t.Fatalf("expected status from fixture, got %s", payload)
	}
	if len(result.Content) == 0 {
		t.Fatal("expected a text fallback for clients without structured content support")
	}
	if err := <-fixture; err != nil {
		t.Fatal(err)
	}
}

type unexpectedAction struct{ name string }

func (e *unexpectedAction) Error() string { return "unexpected bridge action: " + e.name }

func TestGatewayRejectsUnauthorizedAndWrongPath(t *testing.T) {
	handler := gatewayHandler(nil, testToken)
	for _, tc := range []struct {
		path, token string
		want        int
	}{
		{"/mcp", "", http.StatusUnauthorized},
		{"/mcp", "incorrect", http.StatusUnauthorized},
		{"/rpc", testToken, http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got status %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
}

func TestMalformedBridgeResponseReturnsError(t *testing.T) {
	bridge := newPipeBridge(strings.NewReader("not JSON\n"), io.Discard)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := bridge.status(ctx); err == nil {
		t.Fatal("malformed bridge reply was accepted")
	}
}
