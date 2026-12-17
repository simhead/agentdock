package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg/nodecap"
	"tailscale.com/tsnet"
)

var nodeName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type funnelConfig struct {
	Hostname            string                  `json:"hostname"`
	Issuer              string                  `json:"issuer"`
	Introspection       string                  `json:"introspection_endpoint"`
	IntrospectionID     string                  `json:"introspection_client_id"`
	IntrospectionSecret string                  `json:"introspection_client_secret"`
	Grants              map[string]agentGrant   `json:"grants"`
	Clients             map[string]pairedClient `json:"clients"`
}

type funnelState struct {
	Status   string `json:"status"`
	LoginURL string `json:"login_url,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	Problem  string `json:"problem,omitempty"`
	Device   string `json:"device,omitempty"`
	Address  string `json:"address,omitempty"`
}

func readFunnelConfig(path string) (funnelConfig, error) {
	var cfg funnelConfig
	file, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 32<<10+1))
	if err != nil || len(raw) > 32<<10 {
		return cfg, errors.New("Funnel configuration exceeds its size limit")
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return cfg, errors.New("expected exactly one Funnel configuration object")
	}
	if !nodeName.MatchString(cfg.Hostname) {
		return cfg, errors.New("Funnel requires a valid hostname")
	}
	if cfg.Clients != nil {
		if cfg.Issuer != "" || cfg.Introspection != "" || cfg.IntrospectionID != "" ||
			cfg.IntrospectionSecret != "" || cfg.Grants != nil {
			return cfg, errors.New("choose one Funnel authorization mode")
		}
		return cfg, validatePairedClients(cfg.Clients)
	}
	if strings.TrimSpace(cfg.IntrospectionID) == "" ||
		strings.TrimSpace(cfg.IntrospectionSecret) == "" {
		return cfg, errors.New("Funnel requires a valid hostname and OAuth introspection credentials")
	}
	return cfg, cfg.edgeConfig("agentdock.pending.ts.net").validateAuthorization()
}

func (c funnelConfig) edgeConfig(host string) edgeConfig {
	return edgeConfig{
		Resource:      "https://" + host + "/mcp",
		Issuer:        c.Issuer,
		Introspection: c.Introspection,
		Grants:        c.Grants,
	}
}

func funnelHandler(cfg edgeConfig, introspect introspectToken, read notificationReader, now func() time.Time) http.Handler {
	host := strings.TrimPrefix(strings.TrimSuffix(cfg.Resource, "/mcp"), "https://")
	return funnelOrigin(host, newEdgeHandler(cfg, introspect, read, nil, now))
}

func newFunnelHTTPServer(getCertificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)) *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	return &http.Server{
		// ListenFunnel wraps the listener in TLS before http.Server.Serve.
		// Advertise ALPN on that listener as well as enabling HTTP/2 on the server.
		TLSConfig: &tls.Config{
			MinVersion:     tls.VersionTLS12,
			NextProtos:     []string{"h2", "http/1.1"},
			GetCertificate: getCertificate,
		},
		Protocols:         protocols,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       8 * time.Second,
		WriteTimeout:      12 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
}

func funnelOrigin(host string, protected http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Host, host) && !strings.EqualFold(r.Host, host+":443") {
			http.NotFound(w, r)
			return
		}
		protected.ServeHTTP(w, r)
	})
}

func validFunnelHost(value string) bool {
	labels := strings.Split(value, ".")
	if len(value) > 253 || len(labels) < 4 || !strings.HasSuffix(value, ".ts.net") {
		return false
	}
	for _, label := range labels {
		if !nodeName.MatchString(label) {
			return false
		}
	}
	return true
}

func writeFunnelState(path string, state funnelState) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".funnel-status-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := json.NewEncoder(file).Encode(state)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func reportTailscaleLogin(ctx context.Context, client *local.Client, report func(funnelState) error) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastURL := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			status, err := client.StatusWithoutPeers(ctx)
			if err != nil || status.AuthURL == "" || status.AuthURL == lastURL {
				continue
			}
			login, err := url.Parse(status.AuthURL)
			if err == nil && login.Scheme == "https" && login.Host == "login.tailscale.com" && login.User == nil {
				if report(funnelState{Status: "login", LoginURL: status.AuthURL}) == nil {
					lastURL = status.AuthURL
				}
			}
		}
	}
}

func runFunnel(ctx context.Context, configPath, stateDir, statusPath string, bridge *pipeBridge) {
	report := func(state funnelState) error { return writeFunnelState(statusPath, state) }
	if err := serveFunnel(ctx, configPath, stateDir, statusPath+".pair", report, bridge); err != nil && ctx.Err() == nil {
		// In particular, configuration errors must never print the JSON or its secrets.
		_ = report(funnelState{Status: "failed"})
		fmt.Fprintln(os.Stderr, err)
	}
}

func funnelSetupStatus(state *ipnstate.Status) funnelState {
	result := funnelState{Status: "failed"}
	if state.Self == nil {
		result.Problem = "funnel_identity"
		return result
	}
	result.Device = strings.TrimSuffix(state.Self.DNSName, ".")
	for _, addr := range state.TailscaleIPs {
		if result.Address == "" || addr.Is4() {
			result.Address = addr.String()
		}
		if addr.Is4() {
			break
		}
	}
	switch {
	case !validFunnelHost(result.Device) || (state.CurrentTailnet != nil && !state.CurrentTailnet.MagicDNSEnabled):
		result.Problem = "funnel_dns"
	case !state.Self.HasCap(nodecap.HTTPS) || len(state.CertDomains) == 0:
		result.Problem = "funnel_https"
	case !state.Self.HasCap(nodecap.Funnel) || ipn.CheckFunnelPort(443, state.Self) != nil:
		result.Problem = "funnel_permission"
	}
	return result
}

func waitForFunnelSetup(ctx context.Context, client *local.Client, state *ipnstate.Status, report func(funnelState) error) (string, error) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	var last funnelState
	for {
		setup := funnelSetupStatus(state)
		if setup.Problem == "" {
			return setup.Device, nil
		}
		if setup != last {
			if err := report(setup); err != nil {
				return "", errors.New("Funnel: cannot report tailnet setup status")
			}
			fmt.Fprintln(os.Stderr, "Funnel: waiting for tailnet setting:", setup.Problem)
			last = setup
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
			check, cancel := context.WithTimeout(ctx, 3*time.Second)
			updated, err := client.StatusWithoutPeers(check)
			cancel()
			if err == nil && updated != nil {
				state = updated
			}
		}
	}
}

func serveFunnel(ctx context.Context, configPath, stateDir, pairingPath string, report func(funnelState) error, bridge *pipeBridge) error {
	cfg, err := readFunnelConfig(configPath)
	if err != nil {
		return errors.New("Funnel: invalid owner configuration")
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return errors.New("Funnel: cannot create private Tailscale state directory")
	}
	if err := report(funnelState{Status: "starting"}); err != nil {
		return errors.New("Funnel: cannot write status")
	}
	dropLog := func(string, ...any) {}
	node := &tsnet.Server{Hostname: cfg.Hostname, Dir: stateDir, Logf: dropLog, UserLogf: dropLog}
	defer node.Close()
	if err := node.Start(); err != nil {
		return fmt.Errorf("Funnel: start Tailscale: %w", err)
	}
	client, err := node.LocalClient()
	if err != nil {
		return errors.New("Funnel: local Tailscale client unavailable")
	}
	loginCtx, stopLoginReport := context.WithCancel(ctx)
	loginDone := make(chan struct{})
	go func() {
		defer close(loginDone)
		reportTailscaleLogin(loginCtx, client, report)
	}()
	state, err := node.Up(ctx)
	stopLoginReport()
	<-loginDone
	if err != nil {
		return fmt.Errorf("Funnel: Tailscale sign-in: %w", err)
	}
	host, err := waitForFunnelSetup(ctx, client, state, report)
	if err != nil {
		return err
	}
	edge := cfg.edgeConfig(host)
	server := newFunnelHTTPServer(client.GetCertificate)
	listener, err := node.ListenFunnel("tcp", ":443", tsnet.FunnelOnly(), tsnet.FunnelTLSConfig(server.TLSConfig.Clone()))
	if err != nil {
		return fmt.Errorf("Funnel: check MagicDNS, HTTPS, and Funnel permission: %w", err)
	}
	defer listener.Close()
	var handler http.Handler
	if cfg.Clients != nil {
		storePath := filepath.Join(filepath.Dir(stateDir), "agentdock-oauth-grants.json")
		pairing, err := newPairing("https://"+host, pairingPath, storePath, cfg.Clients, time.Now)
		if err != nil {
			return errors.New("Funnel: cannot initialize on-device authorization")
		}
		defer pairing.close()
		edge.Issuer = pairing.origin
		edge.Grants = pairing.grants()
		mcp := newEdgeHandler(edge, pairing.introspect, auditPairedNotifications(bridge.notifications), bridge.notificationHistory, time.Now)
		handler = funnelOrigin(host, pairing.withMCP(mcp))
	} else {
		handler = funnelHandler(edge, tokenIntrospector(cfg.Introspection, cfg.IntrospectionID, cfg.IntrospectionSecret), bridge.notifications, time.Now)
	}
	server.Handler = handler
	defer server.Close()
	stopShutdown := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stopShutdown()
	if err := report(funnelState{Status: "listening", Endpoint: edge.Resource}); err != nil {
		return errors.New("Funnel: cannot report the public endpoint")
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
