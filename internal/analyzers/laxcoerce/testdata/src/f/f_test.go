package f

func lookupInTest(m map[string]any) (string, error) {
	s, ok := m["k"].(string)
	if !ok {
		return "", nil
	}
	return s, nil
}
