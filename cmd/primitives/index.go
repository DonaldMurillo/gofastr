package main

import (
	"os"

	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

func commandTree(root, command string, args []string) (string, func(), error) {
	opts, valid := primitives.ParseCheckArgs(args)
	if command != "check" || !valid || !opts.Staged {
		return root, func() {}, nil
	}
	id, err := primitives.IndexTree(root)
	if err != nil {
		return "", nil, err
	}
	tree, err := os.MkdirTemp("", "gofastr-primitives-index-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tree) }
	if err := primitives.ExportIndex(root, id, tree); err != nil {
		cleanup()
		return "", nil, err
	}
	return tree, cleanup, nil
}
