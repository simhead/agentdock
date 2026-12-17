package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const address = "127.0.0.1:18790"

func gatewayHandler(bridge *pipeBridge, token string) http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "android-mcp-gateway", Version: "0.1.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "phone_status",
		Description: "Read Android device state and the gateway app's notification permission. This tool does not change the phone.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, phoneStatus, error) {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		status, err := bridge.status(ctx)
		if err != nil {
			return nil, phoneStatus{}, errors.New("Android status is unavailable. Check the gateway service on the phone.")
		}
		return nil, status, nil
	})
	addNotificationTool(server, notificationTool, bridge.notifications)
	addNotificationTool(server, notificationHistoryTool, bridge.notificationHistory)
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	expected := sha256.Sum256([]byte(token))
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Values("Authorization")
		if len(authorization) != 1 || !hasToken(authorization[0], expected) || token == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		handler.ServeHTTP(w, r)
	}))
	return mux
}

func hasToken(header string, expected [sha256.Size]byte) bool {
	scheme, value, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	actual := sha256.Sum256([]byte(value))
	return subtle.ConstantTimeCompare(actual[:], expected[:]) == 1
}

func run() error {
	if len(os.Args) == 3 && os.Args[1] == "edge" {
		return runEdge(os.Args[2])
	}
	if len(os.Args) != 1 {
		return errors.New("usage: agentdock [edge config.json]")
	}
	token := os.Getenv("ANDROID_MCP_LOCAL_TOKEN")
	if len(token) < 32 {
		return errors.New("a per-start local gateway token is required")
	}
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		return fmt.Errorf("start local listener: %w", err)
	}
	defer listener.Close()

	bridge := newPipeBridge(os.Stdin, os.Stdout)
	if err := json.NewEncoder(os.Stdout).Encode(bridgeRequest{Action: "ready"}); err != nil {
		return fmt.Errorf("announce readiness: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if config := os.Getenv("AGENTDOCK_FUNNEL_CONFIG"); config != "" {
		funnelDone := make(chan struct{})
		go func() {
			defer close(funnelDone)
			runFunnel(ctx, config, os.Getenv("AGENTDOCK_FUNNEL_STATE_DIR"),
				os.Getenv("AGENTDOCK_FUNNEL_STATUS"), bridge)
		}()
		defer func() {
			cancel()
			select {
			case <-funnelDone:
			case <-time.After(2 * time.Second):
			}
		}()
	}
	server := &http.Server{
		Handler:           gatewayHandler(bridge, token),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       8 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	go func() {
		<-bridge.done
		_ = server.Close()
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
