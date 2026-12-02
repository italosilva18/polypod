//go:build unix

package chatgptauth

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type e3Transport func(*http.Request) (*http.Response, error)

func (f e3Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestE3RefreshSerializesProcessesAndReloadsCredential(t *testing.T) {
	t.Setenv("POLYPOD_EXTERNAL_JOBS", "1")
	path := filepath.Join(t.TempDir(), "account.enc")
	cred := &Credential{Subject: "synthetic", ClientID: "oaiapp_fixture", AccessToken: "old", RefreshToken: "synthetic-refresh", Scopes: []string{requiredScope}, ExpiresAt: time.Now().Add(-time.Hour)}
	if err := NewStore(path).Save(cred); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	transport := e3Transport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		time.Sleep(30 * time.Millisecond)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"access_token":"new","refresh_token":"rotated","expires_in":7200,"scope":"chatgpt.tokens.use.direct"}`)), Header: make(http.Header)}, nil
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m := NewManager(path)
			m.httpClient = &http.Client{Transport: transport}
			token, err := m.AccessToken(context.Background())
			if err != nil || token != "new" {
				t.Error("refresh failed", err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("rotating refresh raced", calls.Load())
	}
}
func TestE3CredentialLockCancellationAndScopeLoss(t *testing.T) {
	t.Setenv("POLYPOD_EXTERNAL_JOBS", "1")
	path := filepath.Join(t.TempDir(), "account.enc")
	m := NewManager(path)
	unlock, err := m.lockE3Credentials(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if release, err := NewManager(path).lockE3Credentials(ctx); err == nil {
		release()
		t.Fatal("lock ignored context")
	}
	unlock()
	cred := &Credential{Subject: "synthetic", ClientID: "oaiapp_fixture", AccessToken: "old", RefreshToken: "synthetic-refresh", Scopes: []string{requiredScope}, ExpiresAt: time.Now().Add(-time.Hour)}
	if err := NewStore(path).Save(cred); err != nil {
		t.Fatal(err)
	}
	m.httpClient = &http.Client{Transport: e3Transport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"access_token":"new","expires_in":7200,"scope":"openid profile"}`)), Header: make(http.Header)}, nil
	})}
	if token, err := m.AccessToken(context.Background()); err == nil || token != "" {
		t.Fatal("plan permission lost after refresh but token released")
	}
}
