package nilfold

func scanInTest(raw any) *APIToken {
	return &APIToken{RevokedAt: timePtrFromRaw(raw)}
}
