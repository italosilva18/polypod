//go:build unix

package chatgptauth

import (
	"bytes"
	"encoding/base64"
	"github.com/costa/polypod/internal/securestorage"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestE3VolumeVaultSmoke(t *testing.T) {
	t.Setenv("POLYPOD_EXTERNAL_JOBS", "1")
	root := os.Getenv("E3_TEST_RECREATE_DIR")
	mode := os.Getenv("E3_TEST_RECREATE_MODE")
	if root == "" {
		root = t.TempDir()
		mode = "both"
	}
	path := filepath.Join(root, "private", "account.enc")
	if mode == "write" || mode == "both" {
		if err := NewStore(path).Save(&Credential{Subject: "synthetic-volume-account", ClientID: "oaiapp_fixture", AccessToken: "synthetic-access", RefreshToken: "synthetic-refresh", Scopes: []string{requiredScope}, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	if mode == "read" || mode == "both" {
		current, err := NewManager(path).Status()
		if err != nil || current == nil || current.Subject != "synthetic-volume-account" || current.AccessToken != "synthetic-access" {
			t.Fatal("vault lost across instance", err)
		}
		key, err := os.ReadFile(path + ".key")
		if err != nil || len(key) != 32 {
			t.Fatal("missing stable key")
		}
		stat, _ := os.Stat(path + ".key")
		if stat.Mode().Perm() != 0600 {
			t.Fatal("key not private")
		}
		// Direct decoding with the volume key proves machine identity is not used.
		raw, err := securestorage.NewFileStorage(path, base64.RawStdEncoding.EncodeToString(key)).Get(credentialKey)
		if err != nil || !bytes.Contains([]byte(raw), []byte("synthetic-volume-account")) {
			t.Fatal("credential bound to hostname")
		}
	}
}
func TestE3VolumeVaultRejectsLostKeyWithoutOverwritingCredentials(t *testing.T) {
	t.Setenv("POLYPOD_EXTERNAL_JOBS", "1")
	path := filepath.Join(t.TempDir(), "account.enc")
	original := []byte("synthetic old encrypted vault")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := NewStore(path).Save(&Credential{Subject: "new", AccessToken: "new"}); err == nil {
		t.Fatal("overwrote vault without its key")
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(original, after) {
		t.Fatal("old vault changed")
	}
	if _, err := os.Lstat(path + ".key"); !os.IsNotExist(err) {
		t.Fatal("silently replaced a lost key")
	}
}
func TestE3VolumeVaultRejectsSymlinkAndPublicKey(t *testing.T) {
	t.Setenv("POLYPOD_EXTERNAL_JOBS", "1")
	for _, symlink := range []bool{false, true} {
		root := t.TempDir()
		path := filepath.Join(root, "account.enc")
		other := filepath.Join(root, "other")
		if err := os.WriteFile(other, bytes.Repeat([]byte{1}, 32), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(other, 0644); err != nil {
			t.Fatal(err)
		}
		if symlink {
			if err := os.Symlink(other, path+".key"); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.WriteFile(path+".key", bytes.Repeat([]byte{1}, 32), 0644); err != nil {
				t.Fatal(err)
			}
		}
		if !symlink {
			if err := os.Chmod(path+".key", 0644); err != nil {
				t.Fatal(err)
			}
		}
		if err := NewStore(path).Save(&Credential{Subject: "synthetic"}); err == nil {
			t.Fatal("unsafe key accepted")
		}
	}
}
