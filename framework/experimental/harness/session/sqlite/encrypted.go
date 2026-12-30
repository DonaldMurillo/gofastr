package sqlite

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// EncryptionMode controls how the session log file is protected.
type EncryptionMode int

const (
	EncryptionNone   EncryptionMode = iota // plaintext SQLite file
	EncryptionAtRest                       // AES-GCM encrypted as <path>.enc while closed
)

// OpenEncrypted opens the log like Open; with EncryptionAtRest and a 32-byte key it first decrypts <path>.enc to an owner-only path.
func OpenEncrypted(path string, mode EncryptionMode, key []byte) (*Store, error) {
	switch mode {
	case EncryptionNone:
		return Open(path)
	case EncryptionAtRest:
		if len(key) != 32 {
			return nil, fmt.Errorf("sqlite: encryption key must be 32 bytes (got %d)", len(key))
		}
		if _, err := os.Stat(path + ".enc"); err == nil {
			if err := transformFile(path+".enc", path, func(ct []byte) ([]byte, error) {
				if len(ct) < 12 {
					return nil, errors.New("sqlite: encrypted file too short")
				}
				return openGCM(key, ct[:12], ct[12:])
			}); err != nil {
				return nil, fmt.Errorf("sqlite: decrypt %s.enc: %w", path, err)
			}
		}
		s, err := Open(path)
		if err != nil {
			return nil, err
		}
		s.encMode, s.encKey = mode, append([]byte(nil), key...)
		return s, nil
	}
	return nil, fmt.Errorf("sqlite: unknown encryption mode %d", mode)
}

// CloseEncrypted closes the store and, under EncryptionAtRest, writes <path>.enc and removes the plaintext file.
func (s *Store) CloseEncrypted() error {
	if err := s.Close(); err != nil || s.encMode != EncryptionAtRest {
		return err
	}
	if err := transformFile(s.path, s.path+".enc", func(plain []byte) ([]byte, error) {
		nonce, ct, err := sealGCM(s.encKey, plain)
		return append(nonce, ct...), err
	}); err != nil {
		return err
	}
	if err := os.Remove(s.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	clear(s.encKey)
	return nil
}

func newAESGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("sqlite: key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealGCM(key, plain []byte) ([]byte, []byte, error) {
	gcm, err := newAESGCM(key)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return nonce, gcm.Seal(nil, nonce, plain, nil), nil
}

func openGCM(key, nonce, ct []byte) ([]byte, error) {
	gcm, err := newAESGCM(key)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() {
		return nil, fmt.Errorf("sqlite: nonce is %d bytes, want %d", len(nonce), gcm.NonceSize())
	}
	return gcm.Open(nil, nonce, ct, nil)
}

func writeOwnerAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := fileperm.WriteOwnerOnly(path+".tmp", data); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func transformFile(inPath, outPath string, fn func([]byte) ([]byte, error)) error {
	raw, err := os.ReadFile(inPath)
	if err != nil {
		return err
	}
	out, err := fn(raw)
	if err != nil {
		return err
	}
	return writeOwnerAtomic(outPath, out)
}
