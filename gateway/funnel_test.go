package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/tailcfg/nodecap"
)

func TestFunnelOnlyServesItsOAuthOrigin(t *testing.T) {
	cfg := edgeConfig{
		Resource: "https://agentdock.example.ts.net/mcp",
		Issuer:   "https://issuer.example.net",
	}
	h := funnelHandler(cfg, func(context.Context, string) (tokenInfo, error) {
		t.Fatal("a metadata or unauthenticated request must not introspect a token")
		return tokenInfo{}, nil
	}, nil, time.Now)
	for _, tc := range []struct {
		host string
		path string
		code int
		want string
	}{
		{"agentdock.example.ts.net", resourceMetadataPath + "/mcp", 200, cfg.Resource},
		{"agentdock.example.ts.net:443", "/mcp", 401, "Bearer token required"},
		{"unexpected.example.net", "/mcp", 404, ""},
		{"agentdock.example.ts.net", "/admin", 404, ""},
	} {
		t.Run(tc.host+tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://"+tc.host+tc.path, nil)
			res := httptest.NewRecorder()
			h.ServeHTTP(res, req)
			if res.Code != tc.code || !strings.Contains(res.Body.String(), tc.want) {
				t.Fatalf("status %d, body %q, want status %d and body containing %q", res.Code, res.Body.String(), tc.code, tc.want)
			}
		})
	}
}

func TestFunnelPreflightShowsNewDeviceNeedsPermission(t *testing.T) {
	state := &ipnstate.Status{
		Self: &ipnstate.PeerStatus{
			DNSName: "agentdock.test.ts.net.",
			CapMap:  tailcfg.NodeCapMap{nodecap.HTTPS: nil},
		},
		TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.105.20.30")},
		CertDomains:  []string{"agentdock.test.ts.net"},
	}
	got := funnelSetupStatus(state)
	if got.Problem != "funnel_permission" || got.Device != "agentdock.test.ts.net" || got.Address != "100.105.20.30" {
		t.Fatalf("missing actionable Funnel setup status: %+v", got)
	}
	if got.Status != "failed" || got.Endpoint != "" || got.LoginURL != "" {
		t.Fatalf("device was not safely held before public exposure: %+v", got)
	}
	state.Self.CapMap[nodecap.Funnel] = nil
	state.Self.CapMap[tailcfg.NodeCapability(string(nodecap.FunnelPorts)+"?ports=443")] = nil
	if got := funnelSetupStatus(state); got.Problem != "" {
		t.Fatalf("eligible device still blocked: %+v", got)
	}
	delete(state.Self.CapMap, nodecap.HTTPS)
	if got := funnelSetupStatus(state); got.Problem != "funnel_https" {
		t.Fatalf("expected a distinct HTTPS error: %+v", got)
	}
}
