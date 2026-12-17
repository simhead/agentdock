package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	refreshLifetime = 30 * 24 * time.Hour
	maxSessions     = 32
	maxRotations    = 4096
	maxSessionBytes = 8 << 20
)

type tokenDigest string

func digestToken(value string) tokenDigest {
	sum := sha256.Sum256([]byte(value))
	return tokenDigest(rawURL64.EncodeToString(sum[:]))
}

type pairedSession struct {
	Client        string        `json:"client"`
	Grant         tokenDigest   `json:"grant"`
	Scope         string        `json:"scope"`
	Access        tokenDigest   `json:"access"`
	AccessExpires int64         `json:"access_expires"`
	Refresh       tokenDigest   `json:"refresh"`
	Expires       int64         `json:"expires"`
	Spent         []tokenDigest `json:"spent,omitempty"`
}

type pairedSessionFile struct {
	Issuer   string          `json:"issuer"`
	Epoch    string          `json:"epoch"`
	Sessions []pairedSession `json:"sessions"`
}

func clientGrantDigest(client pairedClient) tokenDigest {
	redirects := slices.Clone(client.RedirectURIs)
	packages := slices.Clone(client.Packages)
	slices.Sort(redirects)
	slices.Sort(packages)
	raw, _ := json.Marshal(pairedClient{RedirectURIs: redirects, Packages: packages})
	return digestToken(string(raw))
}

func openSessionStore(path string) (*os.File, error) {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

func readSessionEpoch(path string) (string, error) {
	bytes, err := os.ReadFile(path + ".revoke")
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	epoch := strings.TrimSpace(string(bytes))
	if len(epoch) != 36 {
		return "", errors.New("invalid pairing revocation marker")
	}
	return epoch, nil
}

func (p *pairingIssuer) loadSessions() error {
	file, err := os.Open(p.storePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxSessionBytes+1))
	var saved pairedSessionFile
	if err != nil || len(raw) > maxSessionBytes || json.Unmarshal(raw, &saved) != nil || len(saved.Sessions) > maxSessions {
		return errors.New("invalid saved pairing grants")
	}
	if saved.Issuer != p.origin || saved.Epoch != p.epoch {
		return nil
	}
	now := p.now().Unix()
	for _, session := range saved.Sessions {
		if digest, ok := p.grantDigests[session.Client]; ok && session.Expires > now && digest == session.Grant {
			p.sessions = append(p.sessions, session)
		}
	}
	return nil
}

// Called with the issuer mutex held. The Android app writes the marker with an atomic rename.
func (p *pairingIssuer) checkRevocation() error {
	if p.storeLock == nil {
		return errors.New("pairing issuer closed")
	}
	epoch, err := readSessionEpoch(p.storePath)
	if err != nil {
		return err
	}
	if epoch != p.epoch {
		p.epoch = epoch
		p.sessions = nil
		clear(p.codes)
	}
	return nil
}

func (p *pairingIssuer) saveSessions(sessions []pairedSession) error {
	temp, err := os.CreateTemp(filepath.Dir(p.storePath), ".pairing-grants-")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	state := pairedSessionFile{Issuer: p.origin, Epoch: p.epoch, Sessions: sessions}
	err = json.NewEncoder(temp).Encode(state)
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), p.storePath); err != nil {
		return err
	}
	p.sessions = sessions
	return nil
}
