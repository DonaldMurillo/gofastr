package harnesscmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/credstore"
)

var credsWords = map[string]int{"add": 3, "list": 0, "delete": 2, "del": 2, "rm": 2}

func runHarnessCreds(args []string) {
	if len(args) == 0 {
		cli.Fail("Subcommand required.")
		cli.Info("Usage: gofastr harness creds [add|list|delete]")
		cli.OsExit(1)
		return
	}
	if most, known := credsWords[args[0]]; known && len(args)-1 > most {
		cli.Fail("creds %s takes %d arguments, got %d; quote a value that holds spaces.", args[0], most, len(args)-1)
		cli.OsExit(2)
		return
	}
	switch args[0] {
	case "add":
		runHarnessCredsAdd(args[1:])
	case "list":
		runHarnessCredsList(args[1:])
	case "delete", "del", "rm":
		runHarnessCredsDelete(args[1:])
	default:
		cli.Fail("Unknown creds subcommand %q.", args[0])
		cli.Info("Try: add, list, or delete.")
		cli.OsExit(1)
	}
}

func runHarnessCredsAdd(args []string) {
	if len(args) < 3 {
		cli.Fail("Usage: gofastr harness creds add <provider> <account> <secret>")
		cli.OsExit(1)
		return
	}
	provider, account := args[0], args[1]
	secret, err := resolveCredSecret(args[2])
	if err != nil {
		cli.Fail("Cannot resolve secret: %v", err)
		cli.OsExit(1)
		return
	}

	store, err := openCredstore()
	if err != nil {
		cli.Fail("Cannot open credstore: %v", err)
		cli.OsExit(1)
		return
	}
	if err := store.Put(provider, account, secret); err != nil {
		cli.Fail("Cannot store credential: %v", err)
		cli.OsExit(1)
		return
	}
	cli.Success("Stored credential for %s/%s", provider, account)
}

func resolveCredSecret(literal string) (string, error) {
	if strings.TrimSpace(literal) == "" {
		return "", errors.New("the secret is empty (an unset variable?); nothing was stored")
	}
	if literal != "-" {
		fmt.Fprintln(os.Stderr, "warning: a secret passed as an argument is visible to every local process via ps; prefer GOFASTR_HARNESS_SECRET or `add <provider> <account> -` (reads the secret from stdin)")
		return literal, nil
	}
	if env := os.Getenv("GOFASTR_HARNESS_SECRET"); strings.TrimSpace(env) != "" {
		return env, nil
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", fmt.Errorf("read secret from stdin: %w", err)
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", fmt.Errorf("`-` marker given but no secret arrived on stdin (or GOFASTR_HARNESS_SECRET); refusing to store the marker")
	}
	return secret, nil
}

func runHarnessCredsList(args []string) {
	_ = args
	store, err := openCredstore()
	if err != nil {
		cli.Fail("Cannot open credstore: %v", err)
		cli.OsExit(1)
		return
	}
	entries, err := store.List()
	if err != nil {
		cli.Fail("Cannot list credentials: %v", err)
		cli.OsExit(1)
		return
	}
	if len(entries) == 0 {
		cli.Info("No credentials stored.")
		return
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Provider != entries[j].Provider {
			return entries[i].Provider < entries[j].Provider
		}
		return entries[i].Account < entries[j].Account
	})
	fmt.Println()
	fmt.Printf("  %-20s  %s\n", "PROVIDER", "ACCOUNT")
	fmt.Printf("  %-20s  %s\n", "--------", "-------")
	for _, e := range entries {
		cli.Printf("  %-20s  %s\n", e.Provider, e.Account)
	}
	fmt.Println()
}

func runHarnessCredsDelete(args []string) {
	if len(args) < 2 {
		cli.Fail("Usage: gofastr harness creds delete <provider> <account>")
		cli.OsExit(1)
		return
	}
	provider, account := args[0], args[1]
	store, err := openCredstore()
	if err != nil {
		cli.Fail("Cannot open credstore: %v", err)
		cli.OsExit(1)
		return
	}
	if _, err := store.Get(provider, account); errors.Is(err, credstore.ErrNotFound) {
		cli.Fail("No credential stored for %s/%s; `gofastr harness creds list` shows the stored ones", provider, account)
		cli.OsExit(1)
		return
	}
	if err := store.Delete(provider, account); err != nil {
		cli.Fail("Cannot delete credential: %v", err)
		cli.OsExit(1)
		return
	}
	cli.Success("Deleted credential for %s/%s", provider, account)
}

func openCredstore() (*credstore.EncryptedFileStore, error) {
	xdgConfig, err := resolveHarnessXDGConfig()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(xdgConfig, 0o700); err != nil {
		return nil, fmt.Errorf("create config dir: %w", err)
	}
	key, err := deriveCredstoreKeyFromEnv(xdgConfig)
	if err != nil {
		return nil, err
	}
	return credstore.OpenDir(xdgConfig, key)
}

func resolveHarnessXDGConfig() (string, error) {
	if xch := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xch) {
		return filepath.Join(xch, "gofastr", "harness"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("home dir: %w", err)
	}
	return filepath.Join(home, ".config", "gofastr", "harness"), nil
}

func harnessDirs() (config, state string, err error) {
	config, err = resolveHarnessXDGConfig()
	if err != nil {
		return "", "", err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("home dir: %w", err)
	}
	state = filepath.Join(home, ".local", "share", "gofastr", "harness")
	for _, d := range []string{config, state} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", err
		}
	}
	return config, state, nil
}

const noCredstoreKeyHelp = "no credential-store key configured: set GOFASTR_HARNESS_PASSPHRASE, or provide a 32-byte key via GOFASTR_HARNESS_MACHINE_KEY"

func deriveCredstoreKeyFromEnv(xdgConfig string) ([]byte, error) {
	mk, err := machineKeyFromEnv()
	if err != nil {
		return nil, fmt.Errorf("GOFASTR_HARNESS_MACHINE_KEY: %w", err)
	}
	key, err := credstore.DirKey(xdgConfig, mk, os.Getenv("GOFASTR_HARNESS_PASSPHRASE"))
	if errors.Is(err, credstore.ErrNoKey) {
		return nil, errors.New(noCredstoreKeyHelp)
	}
	return key, err
}
