package main

import (
	"net/http"
	"os"
	"strings"
	"time"

	_ "tailscale.com/feature/androidbin"
	"tailscale.com/ipn/localapi"
)

func init() {
	// The standalone Android executable needs the platform resolver and
	// network-interface fallback supplied by feature/androidbin. Go can also
	// use the Conscrypt CA directory on Android versions that ship it.
	if os.Getenv("SSL_CERT_DIR") == "" {
		_ = os.Setenv("SSL_CERT_DIR", "/apex/com.android.conscrypt/cacerts:/system/etc/security/cacerts")
	}
	// Tailscale's standard certificate LocalAPI handler excludes Android. The
	// tsnet private in-process client needs it to obtain Funnel's certificate.
	localapi.Register("cert/", serveAndroidFunnelCertificate)
}

func serveAndroidFunnelCertificate(handler *localapi.Handler, w http.ResponseWriter, r *http.Request) {
	if !handler.PermitCert && !handler.PermitWrite {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	domain, ok := strings.CutPrefix(r.URL.Path, "/localapi/v0/cert/")
	if !ok || !validFunnelHost(domain) || r.URL.Query().Get("type") != "pair" {
		http.Error(w, "Expected a Tailscale certificate pair request", http.StatusBadRequest)
		return
	}
	var validity time.Duration
	if raw := r.URL.Query().Get("min_validity"); raw != "" {
		var err error
		validity, err = time.ParseDuration(raw)
		if err != nil || validity < 0 {
			http.Error(w, "Invalid certificate validity", http.StatusBadRequest)
			return
		}
	}
	pair, err := handler.LocalBackend().GetCertPEMWithValidity(r.Context(), domain, validity)
	if err != nil {
		http.Error(w, "Tailscale certificate unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	_, _ = w.Write(pair.KeyPEM)
	_, _ = w.Write(pair.CertPEM)
}
