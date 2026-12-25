package auditcmd

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
)

func runAuditModel(args []string) {
	usage := func() {
		fmt.Println("Usage: gofastr audit model <status|install|verify> [flags]")
		fmt.Println()
		fmt.Println("Manage the optional local pure-Go GGUF S1 model (~219 MB Q4_0) for `gofastr audit ui`.")
		fmt.Println("Without a downloaded GGUF model, `gofastr audit ui` still runs offline using Tier 0")
		fmt.Println("geometry probes and the built-in zero-download calibrated System One engine.")
		fmt.Println()
		fmt.Println("Subcommands:")
		fmt.Println("  status                            Show model cache directory and installed GGUF status")
		fmt.Println("  install [--file <path>|--url <u>] Install and SHA-256 verify a local GGUF model")
		fmt.Println("          [--sha256 <hex>]")
		fmt.Println("  verify  [--path <file.gguf>]      Verify SHA-256, GGUF metadata, tensors, and tokenizer")
		fmt.Println("          [--sha256 <hex>]")
	}
	if len(args) == 0 {
		usage()
		cli.OsExit(2)
	}
	if args[0] == "--help" || args[0] == "-h" {
		usage()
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
		cli.Fprintf(os.Stderr, "audit model: unknown subcommand %s\n", args[0])
		cli.OsExit(2)
	}
}

func runAuditModelStatus() {
	dir, err := auditgguf.ModelCacheDir()
	if err != nil {
		cli.Fprintf(os.Stderr, "audit model status: %v\n", err)
		cli.OsExit(1)
	}
	cli.Printf("Model cache: %s\n", dir)
	cli.Printf("Built-in calibrated S1 (UI + Code): ready (0 MB download, offline)\n")
	if resolved := auditgguf.ResolveModelPath("gguf"); resolved != "" {
		st, _ := os.Stat(resolved)
		digest, _ := auditgguf.FileSHA256(resolved)
		sizeMB := float64(0)
		if st != nil {
			sizeMB = float64(st.Size()) / (1024 * 1024)
		}
		cli.Printf("Local UI GGUF S1: installed at %s (%.1f MB, sha256=%s)\n", resolved, sizeMB, digest)
	} else {
		cli.Printf("Local UI GGUF S1: not installed (run `gofastr audit model install --file <path.gguf>` or `--url <url>`)\n")
	}
	if resolved := auditgguf.ResolveCodeModelPath("gguf"); resolved != "" {
		st, _ := os.Stat(resolved)
		digest, _ := auditgguf.FileSHA256(resolved)
		sizeMB := float64(0)
		if st != nil {
			sizeMB = float64(st.Size()) / (1024 * 1024)
		}
		cli.Printf("Local Code GGUF S1: installed at %s (%.1f MB, sha256=%s)\n", resolved, sizeMB, digest)
	} else {
		cli.Printf("Local Code GGUF S1: not installed (run `gofastr audit model install --code --file <path.gguf>` or `--url <url>`)\n")
	}
}

func runAuditModelInstall(args []string) {
	var srcFile, srcURL, wantSHA, dest string
	var forCode bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" || arg == "-h" {
			fmt.Println("Usage: gofastr audit model install [--code] [--file <local.gguf> | --url <https://...>] [--sha256 <hex>] [--out <dest>]")
			cli.OsExit(0)
		}
		next := func(flag string) string {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				cli.Fprintf(os.Stderr, "audit model install: %v\n", cli.NeedsValue(flag))
				cli.OsExit(2)
			}
			i++
			return args[i]
		}
		if k, v, ok := strings.Cut(arg, "="); ok {
			switch k {
			case "--file":
				srcFile = v
			case "--url":
				srcURL = v
			case "--sha256":
				wantSHA = v
			case "--out":
				dest = v
			default:
				cli.Fprintf(os.Stderr, "audit model install: unknown flag %s\n", k)
				cli.OsExit(2)
			}
			continue
		}
		switch arg {
		case "--code":
			forCode = true
		case "--file":
			srcFile = next("--file")
		case "--url":
			srcURL = next("--url")
		case "--sha256":
			wantSHA = next("--sha256")
		case "--out":
			dest = next("--out")
		default:
			cli.Fprintf(os.Stderr, "audit model install: unknown flag %s\n", arg)
			cli.OsExit(2)
		}
	}

	if dest == "" {
		var err error
		if forCode {
			dest, err = auditgguf.DefaultCodeModelPath()
		} else {
			dest, err = auditgguf.DefaultModelPath()
		}
		if err != nil {
			cli.Fprintf(os.Stderr, "audit model install: %v\n", err)
			cli.OsExit(1)
		}
	}

	var digest string
	var err error
	if srcFile != "" {
		digest, err = auditgguf.InstallFromFile(srcFile, dest, wantSHA)
	} else {
		spec := auditgguf.DefaultReleaseModel
		if forCode {
			spec = auditgguf.DefaultCodeReleaseModel
		}
		if srcURL == "" {
			srcURL = spec.URL
			if wantSHA == "" {
				wantSHA = spec.SHA256
			}
		}
		digest, err = auditgguf.InstallFromURL(context.Background(), srcURL, dest, wantSHA)
	}
	if err != nil {
		cli.Fprintf(os.Stderr, "audit model install: %v\n", err)
		cli.OsExit(1)
	}
	_, cfg, verr := auditgguf.VerifyGGUF(dest, digest)
	if verr != nil {
		cli.Fprintf(os.Stderr, "audit model install: installed file failed GGUF verification: %v\n", verr)
		cli.OsExit(1)
	}
	cli.Printf("Installed local GGUF model to %s (sha256=%s, arch=%s, layers=%d, dim=%d)\n",
		dest, digest, cfg.Arch, cfg.NLayers, cfg.Dim)
}

func runAuditModelVerify(args []string) {
	var path, wantSHA string
	var forCode bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" || arg == "-h" {
			fmt.Println("Usage: gofastr audit model verify [--code] [--path <file.gguf>] [--sha256 <hex>]")
			cli.OsExit(0)
		}
		if k, v, ok := strings.Cut(arg, "="); ok {
			switch k {
			case "--path":
				path = v
			case "--sha256":
				wantSHA = v
			default:
				cli.Fprintf(os.Stderr, "audit model verify: unknown flag %s\n", k)
				cli.OsExit(2)
			}
			continue
		}
		switch arg {
		case "--code":
			forCode = true
		case "--path":
			if i+1 >= len(args) {
				cli.Fprintf(os.Stderr, "audit model verify: %v\n", cli.NeedsValue("--path"))
				cli.OsExit(2)
			}
			i++
			path = args[i]
		case "--sha256":
			if i+1 >= len(args) {
				cli.Fprintf(os.Stderr, "audit model verify: %v\n", cli.NeedsValue("--sha256"))
				cli.OsExit(2)
			}
			i++
			wantSHA = args[i]
		default:
			cli.Fprintf(os.Stderr, "audit model verify: unknown flag %s\n", arg)
			cli.OsExit(2)
		}
	}
	if path == "" {
		if forCode {
			path = auditgguf.ResolveCodeModelPath("gguf")
		} else {
			path = auditgguf.ResolveModelPath("gguf")
		}
	}
	if path == "" {
		fmt.Fprintln(os.Stderr, "audit model verify: no local GGUF model installed")
		cli.OsExit(1)
	}
	digest, cfg, err := auditgguf.VerifyGGUF(path, wantSHA)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit model verify: %v\n", err)
		cli.OsExit(1)
	}
	cli.Printf("Verified GGUF model %s (sha256=%s, arch=%s, layers=%d, dim=%d, vocab=%d)\n",
		path, digest, cfg.Arch, cfg.NLayers, cfg.Dim, cfg.VocabSize)
}
