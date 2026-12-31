// Package guards pins which functions count as symlink guards, judged
// by their bodies, and when a guard call covers the path of a sink.
package guards

import (
	"errors"
	"os"
	"path/filepath"

	"guardlib"
)

var errLink = errors.New("is a symlink")

type platform struct{ O_NOFOLLOW int }

var plat platform

func refuseLink(p string) error {
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errLink
	}
	return nil
}

func refuseLinkTwice(p string) error {
	if err := refuseLink(filepath.Dir(p)); err != nil {
		return err
	}
	return refuseLink(p)
}

func openNoFollow(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|plat.O_NOFOLLOW, 0)
}

func statsOnly(p string) error {
	_, err := os.Lstat(p)
	return err
}

func guardedLocal(root, name string) error {
	p := filepath.Join(root, name)
	if err := refuseLink(p); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,guarded>`
}

func guardedTransitive(root, name string) error {
	p := filepath.Join(root, name)
	if err := refuseLinkTwice(p); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,guarded>`
}

func guardedNoFollow(root, name string) error {
	p := filepath.Join(root, name)
	if _, err := openNoFollow(p); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,guarded>`
}

func guardedImported(root, name string) error {
	p := filepath.Join(root, name)
	if err := guardlib.RefuseLink(p); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,guarded>`
}

func importedNonGuard(root, name string) error {
	p := filepath.Join(root, name)
	if err := guardlib.Exists(p); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func guardedSameExpression(root, name string) error {
	if err := refuseLink(filepath.Join(root, name)); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, name), nil, 0o600) // want `<joins,guarded>`
}

func guardedParent(root, name string) error {
	p := filepath.Join(root, name)
	if err := refuseLink(filepath.Dir(p)); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,guarded>`
}

func guardedAlias(root, name string) error {
	p := filepath.Join(root, name)
	q := p
	if err := refuseLink(q); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,guarded>`
}

func guardedWrapped(root, name string) error {
	p := filepath.Join(root, name)
	if err := refuseLink(filepath.Clean(p)); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,guarded>`
}

func statsBeforeWrite(root, name string) error {
	p := filepath.Join(root, name)
	if err := statsOnly(p); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func guardsOtherPath(root, name, second string) error {
	p := filepath.Join(root, name)
	if err := refuseLink(second); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func guardAfterWrite(root, name string) error {
	p := filepath.Join(root, name)
	if err := os.WriteFile(p, nil, 0o600); err != nil { // want `<joins>`
		return err
	}
	return refuseLink(p)
}

func guardOnOneBranch(root, name string, strict bool) error {
	p := filepath.Join(root, name)
	if strict {
		if err := refuseLink(p); err != nil {
			return err
		}
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}
