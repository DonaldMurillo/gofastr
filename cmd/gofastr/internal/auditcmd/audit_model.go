package auditcmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
)

func runAuditModel(args []string) {
	if len(args) == 0 {
		printAuditModelUsage()
		cli.OsExit(2)
	}
	if args[0] == "--help" || args[0] == "-h" {
		printAuditModelUsage()
		cli.OsExit(0)
	}

	switch args[0] {
	case "status":
		runAuditModelStatus()
	case "install":
		runAuditModelInstall(args[1:])
	case "verify":
		runAuditModelVerify(args[1:])
	default:
		auditFail(2, "audit model: unknown subcommand %s", args[0])
	}
}

func printAuditModelUsage() {
	fmt.Println("Usage: gofastr audit model <status|install|verify> [flags]")
	fmt.Println()
	fmt.Println("Manage the optional local pure-Go GGUF S1 models for `gofastr audit ui` (~219 MB Q4_0)")
	fmt.Println("and `gofastr audit code` (~369 MB Q8_0). Without a downloaded GGUF model, both audits")
	fmt.Println("still run offline using the built-in zero-download calibrated System One engine.")
	fmt.Println()
	fmt.Println("Subcommands:")
	fmt.Println("  status                             Show model cache directory and installed GGUF status")
	fmt.Println("  install [--code] [--file <path>|--url <u>] [--sha256 <hex>]")
	fmt.Println("                                     Install and SHA-256 verify the default or custom GGUF model")
	fmt.Println("  verify  [--code] [--path <file.gguf>] [--sha256 <hex>]")
	fmt.Println("                                     Verify SHA-256, GGUF metadata, tensors, and tokenizer")
}

func runAuditModelStatus() {
	dir, err := auditgguf.ModelCacheDir()
	if err != nil {
		auditFail(1, "audit model status: %v", err)
	}
	cli.Printf("Model cache: %s\n", dir)
	cli.Printf("Built-in calibrated S1 (UI + Code): ready (0 MB download, offline)\n")
	printModelSlotStatus("Local UI GGUF S1", auditgguf.ResolveModelPath("gguf"),
		"run `gofastr audit model install`")
	printModelSlotStatus("Local Code GGUF S1", auditgguf.ResolveCodeModelPath("gguf"),
		"run `gofastr audit model install --code`")
}

func printModelSlotStatus(label, resolved, hint string) {
	if resolved == "" {
		cli.Printf("%s: not installed (%s)\n", label, hint)
		return
	}
	st, _ := os.Stat(resolved)
	digest, _ := auditgguf.FileSHA256(resolved)
	sizeMB := float64(0)
	if st != nil {
		sizeMB = float64(st.Size()) / (1024 * 1024)
	}
	cli.Printf("%s: installed at %s (%.1f MB, sha256=%s)\n", label, resolved, sizeMB, digest)
}

func runAuditModelInstall(args []string) {
	var srcFile, srcURL, wantSHA, dest string
	var forCode, help bool
	res := parseAuditFlags(args, flagParseSpec{
		strings: map[string]*string{
			"--file":   &srcFile,
			"--url":    &srcURL,
			"--sha256": &wantSHA,
			"--out":    &dest,
		},
		bools: map[string]*bool{"--help": &help, "-h": &help, "--code": &forCode},
	})
	if help {
		fmt.Println("Usage: gofastr audit model install [--code] [--file <local.gguf> | --url <https://...>] [--sha256 <hex>] [--out <dest>]")
		cli.OsExit(0)
	}
	checkAuditFlagResult("audit model install", res)
	if srcFile != "" && srcURL != "" {
		auditFail(2, "audit model install: pass either --file or --url, not both")
	}

	dest, err := resolveModelInstallDest(dest, forCode)
	if err != nil {
		auditFail(1, "audit model install: %v", err)
	}
	digest, cfg, err := installAndVerifyModel(srcFile, srcURL, dest, wantSHA, forCode)
	if err != nil {
		auditFail(1, "audit model install: %v", err)
	}
	cli.Printf("Installed local GGUF model to %s (sha256=%s, arch=%s, layers=%d, dim=%d)\n",
		dest, digest, cfg.Arch, cfg.NLayers, cfg.Dim)
}

func installAndVerifyModel(srcFile, srcURL, dest, wantSHA string, forCode bool) (string, *auditgguf.ModelConfig, error) {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp(dir, ".gofastr-model-stage-*.gguf")
	if err != nil {
		return "", nil, err
	}
	staged := f.Name()
	_ = f.Close()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(staged)
		}
	}()

	digest, err := installModelArtifact(srcFile, srcURL, staged, wantSHA, forCode)
	if err != nil {
		return "", nil, err
	}
	_, cfg, verr := auditgguf.VerifyGGUF(staged, digest)
	if verr != nil {
		return "", nil, fmt.Errorf("staged file failed GGUF verification: %w", verr)
	}
	if err := os.Rename(staged, dest); err != nil {
		return "", nil, err
	}
	renamed = true
	return digest, cfg, nil
}

func resolveModelInstallDest(dest string, forCode bool) (string, error) {
	if dest != "" {
		return dest, nil
	}
	if forCode {
		return auditgguf.DefaultCodeModelPath()
	}
	return auditgguf.DefaultModelPath()
}

func defaultReleaseSpec(forCode bool) auditgguf.ReleaseModelSpec {
	if forCode {
		return auditgguf.DefaultCodeReleaseModel
	}
	return auditgguf.DefaultReleaseModel
}

func installModelArtifact(srcFile, srcURL, dest, wantSHA string, forCode bool) (string, error) {
	if srcFile != "" {
		return auditgguf.InstallFromFile(srcFile, dest, wantSHA)
	}
	if srcURL == "" {
		spec := defaultReleaseSpec(forCode)
		srcURL = spec.URL
		if wantSHA == "" {
			wantSHA = spec.SHA256
		}
		if srcURL == "" || wantSHA == "" {
			return "", fmt.Errorf("default release %s has no pinned URL/SHA-256; pass --url <https://...> or --file <local.gguf>", spec.Name)
		}
	}
	return auditgguf.InstallFromURL(context.Background(), srcURL, dest, wantSHA)
}

func isDisabledModelSpec(spec string) bool {
	switch strings.ToLower(strings.TrimSpace(spec)) {
	case "off", "none", "false", "0":
		return true
	default:
		return false
	}
}

func isExplicitModelPath(spec string) bool {
	if isDisabledModelSpec(spec) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(spec)) {
	case "", "auto", "gguf", "local":
		return false
	default:
		return true
	}
}

func runAuditModelVerify(args []string) {
	var path, wantSHA string
	var forCode, help bool
	res := parseAuditFlags(args, flagParseSpec{
		strings: map[string]*string{"--path": &path, "--sha256": &wantSHA},
		bools:   map[string]*bool{"--help": &help, "-h": &help, "--code": &forCode},
	})
	if help {
		fmt.Println("Usage: gofastr audit model verify [--code] [--path <file.gguf>] [--sha256 <hex>]")
		cli.OsExit(0)
	}
	checkAuditFlagResult("audit model verify", res)

	path = resolveModelVerifyPath(path, forCode)
	if path == "" {
		auditFail(1, "audit model verify: no local GGUF model installed")
	}
	digest, cfg, err := auditgguf.VerifyGGUF(path, wantSHA)
	if err != nil {
		auditFail(1, "audit model verify: %v", err)
	}
	cli.Printf("Verified GGUF model %s (sha256=%s, arch=%s, layers=%d, dim=%d, vocab=%d)\n",
		path, digest, cfg.Arch, cfg.NLayers, cfg.Dim, cfg.VocabSize)
}

func resolveModelVerifyPath(path string, forCode bool) string {
	if path != "" {
		return path
	}
	if forCode {
		return auditgguf.ResolveCodeModelPath("gguf")
	}
	return auditgguf.ResolveModelPath("gguf")
}
