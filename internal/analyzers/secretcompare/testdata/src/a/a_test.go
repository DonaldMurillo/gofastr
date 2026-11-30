package a

// A test compares the token it minted with the one it read back.
func sameToken(token, gotToken string) bool {
	return token == gotToken
}
