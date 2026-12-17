//go:build linux || darwin

package aivault

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

func (v *Vault) key(create bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := v.lookup(ctx)
	if err == nil {
		return b, nil
	}
	if !create {
		return nil, ErrVault
	}
	if _, err = os.Lstat(v.path); !errors.Is(err, fs.ErrNotExist) {
		return nil, ErrVault
	}
	var generated [32]byte
	rand.Read(generated[:])
	key := hex.EncodeToString(generated[:])
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, security, "-i")
		cmd.Stdin = strings.NewReader("add-generic-password -s " + service + " -a " + v.id + " -w " + key + "\n")
	} else {
		cmd = exec.CommandContext(ctx, secret, "store", "--label=GoFastr local AI", "service", service, "profile", v.id)
		cmd.Stdin = strings.NewReader(key)
	}
	if cmd.Run() != nil {
		return nil, ErrVault
	}
	b, err = v.lookup(ctx)
	if err != nil || subtle.ConstantTimeCompare(generated[:], b) != 1 {
		return nil, ErrVault
	}
	return b, nil
}

func (v *Vault) protect(data []byte, encrypt bool) ([]byte, error) {
	key, err := v.key(encrypt)
	if err != nil {
		return nil, ErrVault
	}
	return crypt(key, data, []byte(v.id), encrypt)
}
func crypt(key, data, scope []byte, encrypt bool) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrVault
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, ErrVault
	}
	if encrypt {
		return aead.Seal(nil, nil, data, scope), nil
	}
	raw, err := aead.Open(nil, nil, data, scope)
	if err != nil {
		return nil, ErrVault
	}
	return raw, nil
}

const service = "dev.gofastr.ai"
const security = "/usr/bin/security"
const secret = "/usr/bin/secret-tool"

func (v *Vault) lookup(ctx context.Context) ([]byte, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, security, "find-generic-password", "-s", service, "-a", v.id, "-w")
	} else {
		cmd = exec.CommandContext(ctx, secret, "lookup", "service", service, "profile", v.id)
	}
	cmd.WaitDelay = 2 * time.Second
	data, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	b, err := hex.DecodeString(strings.TrimSpace(string(data)))
	if err != nil || len(b) != 32 {
		return nil, ErrVault
	}
	return b, nil
}
