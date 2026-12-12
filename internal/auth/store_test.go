package auth

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileStoreIsExplicitAndRestrictive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials", "tokens.json")
	store := NewFileStore(path)
	token := TokenSet{AccessToken: "secret", RefreshToken: "refresh", Expiry: time.Now().Add(time.Hour)}
	if err := store.Put("twitch", token); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("token file permissions are %o, want 600", info.Mode().Perm())
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("twitch"); err == nil {
		t.Fatal("insecure token file permissions were accepted")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get("twitch")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != token.AccessToken || got.RefreshToken != token.RefreshToken {
		t.Fatalf("stored token differs: %#v", got)
	}
}

func TestOpenBrowserRejectsNonWebURLs(t *testing.T) {
	if err := OpenBrowser("file:///etc/passwd"); err == nil {
		t.Fatal("file URL was accepted as an authorization page")
	}
}
