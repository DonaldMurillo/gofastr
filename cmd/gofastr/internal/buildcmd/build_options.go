package buildcmd

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/wasmcmd"
)

type buildOptions struct {
	output       string
	pkg          string
	ldflags      string
	noGenerate   bool
	noA11y       bool
	noEmbedCheck bool
	noContracts  bool

	allowUnverifiedEmbeds bool

	target, envFile string
	check           bool
	project         *wasmcmd.Project
}

func parseBuildOptions(args []string) (buildOptions, error) {
	opts := buildOptions{output: "bin/server", pkg: "."}
	seen, err := cli.ParseFlags(args, map[string]*string{
		"--pkg":      &opts.pkg,
		"--output":   &opts.output,
		"-o":         &opts.output,
		"--ldflags":  &opts.ldflags,
		"--target":   &opts.target,
		"--env-file": &opts.envFile,
	}, map[string]*bool{
		"--no-generate":             &opts.noGenerate,
		"--no-a11y":                 &opts.noA11y,
		"--no-embed-check":          &opts.noEmbedCheck,
		"--no-contracts":            &opts.noContracts,
		"--allow-unverified-embeds": &opts.allowUnverifiedEmbeds,
		"--check":                   &opts.check,
	}, validateBuildValue)
	if err != nil {
		return buildOptions{}, fmt.Errorf("build: %w", err)
	}
	outputSet := seen["--output"] || seen["-o"]
	switch {
	case opts.target == "" && opts.check:
		return buildOptions{}, errors.New("build: --check needs --target=browser or --target=cloudflare")
	case opts.check && (outputSet || opts.envFile != "" || seen["--ldflags"]):
		return buildOptions{}, errors.New("build: --check writes nothing, so --output, --env-file and --ldflags do nothing beside it")
	case opts.target != "" && seen["--ldflags"]:
		return buildOptions{}, errors.New("build: --ldflags is not supported with --target")
	case opts.target != "browser" && opts.envFile != "":
		return buildOptions{}, errors.New("build: --env-file is for --target=browser; a Worker reads the vars and secrets of its wrangler.jsonc")
	case opts.target != "" && !outputSet:
		opts.output = filepath.Join("dist", opts.target)
	}
	return opts, nil
}

func validateBuildValue(flag, value string) error {
	switch flag {
	case "--pkg":
		if value == "" || strings.HasPrefix(value, "-") {
			return fmt.Errorf("%s requires a package path", flag)
		}
	case "--target":
		if !slices.Contains(wasmcmd.Targets, value) {
			return fmt.Errorf("%s takes %s, not %q", flag, strings.Join(wasmcmd.Targets, " or "), value)
		}
	case "--env-file":
		if value == "" {
			return fmt.Errorf("%s requires a file path", flag)
		}
	case "--output", "-o":
		if value == "" {
			return fmt.Errorf("%s requires an output path", flag)
		}
	}
	return nil
}
