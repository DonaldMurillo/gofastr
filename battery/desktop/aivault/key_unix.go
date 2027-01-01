//go:build linux || darwin

package aivault

import (
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

func (v *Vault) key(create bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := v.lookup(ctx)
	if err == nil {
		return b, nil
	}
	if _, statErr := os.Lstat(v.path); !create || !errors.Is(statErr, fs.ErrNotExist) {
		return nil, cmp.Or(keyringRefusal(err), ErrVault)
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
	cmd.WaitDelay = 2 * time.Second
	// Output, not Run, keeps what the tool says on stderr.
	if _, err = cmd.Output(); err != nil {
		return nil, cmp.Or(keyringRefusal(err), ErrVault)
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
		return nil, err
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

func keyringRefusal(err error) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s is missing; install libsecret-tools (Debian, Ubuntu) or libsecret (Fedora, Arch)", ErrVault, secret)
	}
	var exit *exec.ExitError
	killed := errors.As(err, &exit) && !exit.Exited()
	if killed || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: the keyring did not answer; unlock it and try again", ErrVault)
	}
	if exit == nil {
		return nil
	}
	if said := strings.TrimSpace(textsafe.ScrubControlBytes(string(exit.Stderr))); said != "" {
		return fmt.Errorf("%w: no keyring such as GNOME Keyring or KWallet answers on the session bus, or it stayed locked (%s)", ErrVault, said)
	}
	return nil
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
