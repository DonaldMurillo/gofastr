// Package credstore stores provider credentials in an AES-GCM encrypted file.
package credstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"golang.org/x/crypto/pbkdf2"
)

type (
	// Store holds secrets addressed by a (provider, account) pair.
	Store interface {
		Get(provider, account string) (string, error)
		Put(provider, account, secret string) error
		Delete(provider, account string) error
		List() ([]Entry, error)
	}
	// Entry describes a stored credential without its secret value.
	Entry struct{ Provider, Account string }
	// EncryptedFileStore is a Store kept as an AES-GCM encrypted JSON file.
	EncryptedFileStore struct {
		path   string
		key    []byte
		mu     sync.Mutex
		loaded bool
		data   struct {
			Entries map[string]string `json:"entries"`
		}
	}
)

var (
	// ErrNoKey is DirKey's refusal when neither a 32-byte machine key nor a passphrase is set.
	ErrNoKey = errors.New("credstore: need a passphrase or a 32-byte machine key")
	// ErrNotFound is returned by Get when the (provider, account) pair has no entry.
	ErrNotFound = errors.New("credstore: not found")
	// ErrAmbiguousLegacyKey is returned by Get when the pair's only entry is a legacy key with several possible splits.
	ErrAmbiguousLegacyKey = errors.New("credstore: ambiguous legacy credential key; re-enter the credential")
)

// NewEncryptedFileStore returns a store at path sealed with a 32-byte key.
func NewEncryptedFileStore(path string, key []byte) (*EncryptedFileStore, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("credstore: key must be 32 bytes (got %d)", len(key))
	}
	if err := fileperm.MkdirPrivate(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return &EncryptedFileStore{path: path, key: slices.Clone(key)}, nil
}

// DeriveKey / OpenDir / MachineKey derive keys and open the store file.
func DeriveKey(passphrase, salt []byte) []byte {
	return pbkdf2.Key(passphrase, salt, 200_000, 32, sha256.New)
}

// OpenDir opens the store file creds.enc in dir, sealed with key.
func OpenDir(dir string, key []byte) (*EncryptedFileStore, error) {
	return NewEncryptedFileStore(filepath.Join(dir, "creds.enc"), key)
}

// MachineKey derives a 32-byte key from machine-stable inputs, for runs with no passphrase.
func MachineKey(hostname string, extra []byte) []byte {
	sum := sha256.Sum256(append([]byte("gofastr-harness-machine-key-v1\x00"+hostname+"\x00"), extra...))
	return sum[:]
}

// DirKey returns machineKey when it is 32 bytes, else DeriveKey(pass, salt) from dir/salt.
func DirKey(dir string, machineKey []byte, pass string) ([]byte, error) {
	if len(machineKey) == 32 {
		return machineKey, nil
	}
	if pass == "" {
		return nil, ErrNoKey
	}
	if err := fileperm.MkdirPrivate(dir); err != nil {
		return nil, err
	}
	salt, err := readOrCreateSalt(filepath.Join(dir, "salt"))
	if err != nil {
		return nil, fmt.Errorf("salt: %w", err)
	}
	return DeriveKey([]byte(pass), salt), nil
}

func readOrCreateSalt(path string) ([]byte, error) {
	if data, err := os.ReadFile(path); err == nil && len(data) >= 16 {
		return data, nil
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("generate salt: %w", err)
	}
	if err := fileperm.WriteOwnerOnly(path, salt); err != nil {
		return nil, fmt.Errorf("write salt: %w", err)
	}
	return salt, nil
}
func (s *EncryptedFileStore) run(fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return err
	}
	return fn()
}
func (s *EncryptedFileStore) Get(provider, account string) (val string, err error) {
	err = s.run(func() error {
		if v, ok := s.data.Entries[credentialKey(provider, account)]; ok {
			val = v
			return nil
		}
		key := provider + "|" + account
		v, ok := s.data.Entries[key]
		if !ok {
			return ErrNotFound
		}
		if strings.Count(key, "|") > 1 {
			return fmt.Errorf("%w: %q", ErrAmbiguousLegacyKey, key)
		}
		val = v
		return nil
	})
	return
}
func (s *EncryptedFileStore) Put(provider, account, secret string) error {
	return s.run(func() error {
		s.data.Entries[credentialKey(provider, account)] = secret
		delete(s.data.Entries, provider+"|"+account)
		return s.saveLocked()
	})
}
func (s *EncryptedFileStore) Delete(provider, account string) error {
	return s.run(func() error {
		delete(s.data.Entries, credentialKey(provider, account))
		delete(s.data.Entries, provider+"|"+account)
		return s.saveLocked()
	})
}
func (s *EncryptedFileStore) List() (out []Entry, err error) {
	err = s.run(func() error {
		out = make([]Entry, 0, len(s.data.Entries))
		for k := range s.data.Entries {
			if entry, ok := parseCredentialKey(k); ok {
				out = append(out, entry)
			} else if strings.Count(k, "|") > 1 {
				for i := range len(k) {
					if k[i] == '|' {
						out = append(out, Entry{k[:i], k[i+1:]})
					}
				}
			}
		}
		return nil
	})
	return
}
func credentialKey(provider, account string) string {
	return "v1:" + base64.RawURLEncoding.EncodeToString([]byte(provider)) + ":" + base64.RawURLEncoding.EncodeToString([]byte(account))
}
func parseCredentialKey(key string) (Entry, bool) {
	if rest, ok := strings.CutPrefix(key, "v1:"); ok {
		if p, a, ok := strings.Cut(rest, ":"); ok {
			pb, pe := base64.RawURLEncoding.DecodeString(p)
			ab, ae := base64.RawURLEncoding.DecodeString(a)
			if pe == nil && ae == nil {
				return Entry{string(pb), string(ab)}, true
			}
		}
	}
	p, a, ok := strings.Cut(key, "|")
	return Entry{p, a}, ok && strings.Count(key, "|") == 1
}
func (s *EncryptedFileStore) loadLocked() error {
	if s.loaded {
		return nil
	}
	raw, err := os.ReadFile(s.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("credstore: read %s: %w", s.path, err)
	}
	s.data.Entries = nil
	if err == nil {
		plain, err := decrypt(s.key, raw)
		if err != nil {
			return fmt.Errorf("credstore: decrypt: %w", err)
		}
		if len(plain) > 0 {
			if err := json.Unmarshal(plain, &s.data); err != nil {
				return fmt.Errorf("credstore: parse: %w", err)
			}
		}
	}
	if s.data.Entries == nil {
		s.data.Entries = map[string]string{}
	}
	s.loaded = true
	return nil
}
func (s *EncryptedFileStore) saveLocked() error {
	plain, err := json.Marshal(&s.data)
	if err == nil {
		var enc []byte
		if enc, err = encrypt(s.key, plain); err == nil {
			if err = fileperm.ReplaceOwnerOnly(s.path, enc); err != nil {
				return fmt.Errorf("credstore: write: %w", err)
			}
		}
	}
	return err
}
func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
func encrypt(key, plain []byte) ([]byte, error) {
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return []byte(base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, plain, nil))), nil
}
func decrypt(key, b64 []byte) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(string(b64))
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, errors.New("credstore: ciphertext too short")
	}
	return gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
}
