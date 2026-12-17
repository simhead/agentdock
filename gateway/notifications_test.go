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
)

func TestNotificationHistoryOverLocalMCP(t *testing.T) {
	replies, responder := io.Pipe()
	receiver, requests := io.Pipe()
	t.Cleanup(func() { _ = replies.Close(); _ = receiver.Close() })
	seen := make(chan bridgeRequest, 1)
	go func() {
		defer responder.Close()
		var request bridgeRequest
		if json.NewDecoder(receiver).Decode(&request) == nil {
			seen <- request
			_ = json.NewEncoder(responder).Encode(bridgeReply{Notifications: []notificationPreview{
				{Package: "com.kakao.talk", Text: "newer"},
				{Package: "com.kakao.talk", Text: "earlier"},
				{Package: "com.other.app", Text: "private other app"},
			}})
		}
	}()
	const token = "test-local-history-token"
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"phone_notification_history","arguments":{"package":"com.kakao.talk","limit":3}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	req.Header.Set("Authorization", "Bearer "+token)
	result := httptest.NewRecorder()
	gatewayHandler(newPipeBridge(replies, requests), token).ServeHTTP(result, req)
	body := result.Body.String()
	if result.Code != http.StatusOK || !strings.Contains(body, "newer") || !strings.Contains(body, "earlier") ||
		strings.Contains(body, "private other app") {
		t.Fatalf("unexpected notification history response: %d %s", result.Code, body)
	}
	request := <-seen
	if request.Action != "phone_notification_history" || request.Package != "com.kakao.talk" || request.Limit != 3 {
		t.Fatalf("incorrect history bridge request: %+v", request)
	}
}

func TestNotificationBridgeLimitsAndFiltersSource(t *testing.T) {
	replies, responder := io.Pipe()
	receiver, requests := io.Pipe()
	defer requests.Close()
	defer receiver.Close()
	defer responder.Close()
	defer replies.Close()

	sent := make(chan map[string]any, 1)
	go func() {
		var message map[string]any
		if json.NewDecoder(receiver).Decode(&message) != nil {
			return
		}
		sent <- message
		io.WriteString(responder, `{"notifications":[{"package":"com.kakao.talk","text":"Today's meeting moved"},{"package":"org.example.other","text":"unrelated private data"}]}`+"\n")
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	bridge := newPipeBridge(replies, requests)
	items, err := bridge.notifications(ctx, "com.kakao.talk", 4)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case request := <-sent:
		if request["action"] != "phone_notifications" || request["package"] != "com.kakao.talk" || request["limit"] != float64(4) {
			t.Fatalf("unexpected pipe request: %v", request)
		}
	case <-ctx.Done():
		t.Fatal("no notification request reached the pipe")
	}
	if len(items) != 1 || items[0].Text != "Today's meeting moved" {
		t.Fatalf("package filter did not hold: %+v", items)
	}
}

func TestNotificationInput(t *testing.T) {
	for _, pkg := range []string{"", "com.kakao.*", "com.kakao.talk ", "com/kakao/talk"} {
		if _, err := (notificationInput{Package: pkg}).limit(); err == nil {
			t.Errorf("accepted invalid package %q", pkg)
		}
	}
	for _, n := range []int{0, -1, 11} {
		if _, err := (notificationInput{Package: "com.kakao.talk", Limit: &n}).limit(); err == nil {
			t.Errorf("accepted invalid limit %d", n)
		}
	}
	if limit, err := (notificationInput{Package: "org.example.chat"}).limit(); err != nil || limit != 5 {
		t.Fatalf("valid third-party package rejected: %d, %v", limit, err)
	}
}

func TestNotificationPermissionErrorIsActionable(t *testing.T) {
	in := strings.NewReader(`{"error":"notification_access_required"}` + "\n")
	var request strings.Builder
	_, err := exchangeBridge(json.NewEncoder(&request), singleReply(in), bridgeRequest{Action: "phone_notifications"})
	if err == nil || !strings.Contains(err.Error(), "notification access") {
		t.Fatalf("expected notification access hint, got %v", err)
	}
}

func singleReply(in io.Reader) <-chan []byte {
	data, _ := io.ReadAll(in)
	c := make(chan []byte, 1)
	c <- data
	close(c)
	return c
}
