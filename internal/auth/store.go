package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

const service = "tsubame"

type TokenSet struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
	TokenType    string    `json:"token_type,omitempty"`
}

type Store interface {
	Get(platform string) (TokenSet, error)
	Put(platform string, token TokenSet) error
}

type KeyringStore struct{}

func (KeyringStore) Get(platform string) (TokenSet, error) {
	value, err := keyring.Get(service, platform)
	if err != nil {
		return TokenSet{}, err
	}
	var token TokenSet
	if err := json.Unmarshal([]byte(value), &token); err != nil {
		return TokenSet{}, fmt.Errorf("decode %s token from keyring: %w", platform, err)
	}
	return token, nil
}

func (KeyringStore) Put(platform string, token TokenSet) error {
	value, err := json.Marshal(token)
	if err != nil {
		return err
	}
	if err := keyring.Set(service, platform, string(value)); err != nil {
		return fmt.Errorf("OS keyring unavailable: %w (on Linux, unlock a Secret Service keyring or explicitly use --token-store=file)", err)
	}
	return nil
}

type FileStore struct {
	path string
	mu   sync.Mutex
}

func NewFileStore(path string) *FileStore { return &FileStore{path: path} }

func (s *FileStore) Get(platform string) (TokenSet, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := os.Stat(s.path)
	if err != nil {
		return TokenSet{}, err
	}
	if info.Mode().Perm() != 0600 {
		return TokenSet{}, fmt.Errorf("token file permissions are %o; restrict it with chmod 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return TokenSet{}, err
	}
	var tokens map[string]TokenSet
	if err := json.Unmarshal(data, &tokens); err != nil {
		return TokenSet{}, fmt.Errorf("decode token file: %w", err)
	}
	token, ok := tokens[platform]
	if !ok {
		return TokenSet{}, errors.New("token not found")
	}
	return token, nil
}

func (s *FileStore) Put(platform string, token TokenSet) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tokens := make(map[string]TokenSet)
	if data, err := os.ReadFile(s.path); err == nil {
		if err := json.Unmarshal(data, &tokens); err != nil {
			return fmt.Errorf("decode token file: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	tokens[platform] = token
	data, err := json.MarshalIndent(tokens, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, s.path)
}
