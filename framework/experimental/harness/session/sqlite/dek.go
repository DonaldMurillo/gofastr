package sqlite

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// DEKHeader is the on-disk JSON of an AES-GCM-wrapped data-encryption key.
type DEKHeader struct {
	Version  int    `json:"version"`
	Nonce    []byte `json:"nonce"`
	Wrapped  []byte `json:"wrapped"`
	Metadata string `json:"meta,omitempty"`
}

const dekHeaderVersion = 1

// LoadOrCreateDEK unwraps the DEK at <dbPath>.dek with the 32-byte kek, creating one only when the header does not exist, and returns it with the header path.
func LoadOrCreateDEK(dbPath string, kek []byte) ([]byte, string, error) {
	if len(kek) != 32 {
		return nil, "", errors.New("sqlite: KEK must be 32 bytes")
	}
	headerPath := dbPath + ".dek"
	data, err := os.ReadFile(headerPath)
	if err == nil {
		dek, err := readDEKHeader(data, kek)
		return dek, headerPath, err
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, "", fmt.Errorf("sqlite: read DEK header: %w", err)
	}
	dek := make([]byte, 32)
	_, _ = rand.Read(dek)
	return dek, headerPath, writeDEKHeader(headerPath, kek, dek, "kek=machine")
}

func readDEKHeader(data, key []byte) ([]byte, error) {
	var h DEKHeader
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, err
	}
	if h.Version != dekHeaderVersion {
		return nil, fmt.Errorf("sqlite: DEK header version %d not supported", h.Version)
	}
	return openGCM(key, h.Nonce, h.Wrapped)
}

// RotateKEK re-wraps the DEK under newKEK without touching the database; oldKEK no longer unwraps it.
func RotateKEK(dbPath string, oldKEK, newKEK []byte) error {
	dek, headerPath, err := LoadOrCreateDEK(dbPath, oldKEK)
	if err != nil {
		return err
	}
	return writeDEKHeader(headerPath, newKEK, dek, "kek=rotated")
}

// ExportDEK writes the DEK to outPath, owner-only, wrapped under a 32-byte symmetric recipientKey for escrow.
func ExportDEK(dbPath string, kek, recipientKey []byte, outPath string) error {
	if len(recipientKey) != 32 {
		return errors.New("sqlite: recipient key must be 32 bytes")
	}
	dek, _, err := LoadOrCreateDEK(dbPath, kek)
	if err != nil {
		return err
	}
	return writeDEKHeader(outPath, recipientKey, dek, "exported-for-recipient")
}

// ImportDEK unwraps an ExportDEK file with recipientKey and installs it as dbPath's DEK under localKEK.
func ImportDEK(dbPath, exportedPath string, recipientKey, localKEK []byte) error {
	data, err := os.ReadFile(exportedPath)
	if err != nil {
		return err
	}
	dek, err := readDEKHeader(data, recipientKey)
	if err != nil {
		return fmt.Errorf("sqlite: ImportDEK unwrap: %w", err)
	}
	return writeDEKHeader(dbPath+".dek", localKEK, dek, "kek=imported")
}

func writeDEKHeader(path string, kek, dek []byte, meta string) error {
	nonce, wrapped, err := sealGCM(kek, dek)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(DEKHeader{Version: dekHeaderVersion, Nonce: nonce, Wrapped: wrapped, Metadata: meta}, "", "  ")
	if err != nil {
		return err
	}
	return writeOwnerAtomic(path, data)
}

// OpenWithKEK opens dbPath with EncryptionAtRest under the DEK that kek unwraps, creating the DEK on first use.
func OpenWithKEK(dbPath string, kek []byte) (*Store, error) {
	dek, _, err := LoadOrCreateDEK(dbPath, kek)
	if err != nil {
		return nil, err
	}
	return OpenEncrypted(dbPath, EncryptionAtRest, dek)
}
