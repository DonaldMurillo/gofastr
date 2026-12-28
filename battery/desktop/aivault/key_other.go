//go:build !windows && !darwin && !linux

package aivault

func (v *Vault) protect([]byte, bool) ([]byte, error) { return nil, ErrVault }
