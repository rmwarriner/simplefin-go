// Package credstore keeps SimpleFIN access URLs in the OS keychain, falling
// back to a 0600 file when no keychain is available.
package credstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zalando/go-keyring"
)

const service = "simplefin-go"

// EnvAccessURL overrides any stored credential.
const EnvAccessURL = "SIMPLEFIN_ACCESS_URL"

// ErrNotFound means no credential is stored for the profile.
var ErrNotFound = errors.New("no SimpleFIN credentials stored for this profile; run `simplefin-go setup`")

// Store reads and writes credentials for profiles.
type Store struct {
	Dir        string // directory for the file fallback
	UseKeyring bool
}

// New returns a store whose file fallback lives under dir.
func New(dir string) *Store {
	return &Store{Dir: dir, UseKeyring: os.Getenv("SIMPLEFIN_NO_KEYRING") == ""}
}

func (s *Store) file(profile string) string {
	return filepath.Join(s.Dir, "credentials", profile)
}

// Get returns the access URL and where it came from ("env", "keyring", "file").
func (s *Store) Get(profile string) (string, string, error) {
	if v := strings.TrimSpace(os.Getenv(EnvAccessURL)); v != "" {
		return v, "env", nil
	}
	if s.UseKeyring {
		v, err := keyring.Get(service, profile)
		if err == nil && v != "" {
			return v, "keyring", nil
		}
	}
	b, err := os.ReadFile(s.file(profile))
	if err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b)), "file", nil
	}
	return "", "", ErrNotFound
}

// Set stores the access URL, preferring the keychain. It returns where the
// credential was stored.
func (s *Store) Set(profile, accessURL string) (string, error) {
	if s.UseKeyring {
		if err := keyring.Set(service, profile, accessURL); err == nil {
			_ = os.Remove(s.file(profile))
			return "keyring", nil
		}
	}
	p := s.file(profile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, []byte(accessURL+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("writing credential file: %w", err)
	}
	return "file", nil
}

// Delete removes the stored credential from every backend.
func (s *Store) Delete(profile string) error {
	if s.UseKeyring {
		if err := keyring.Delete(service, profile); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			// Keep going: the file may still hold it.
			_ = err
		}
	}
	if err := os.Remove(s.file(profile)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
