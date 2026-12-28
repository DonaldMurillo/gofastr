package a

// A test literal in another case covers the arm.
func allowedLang(s string) bool {
	switch s {
	case "rust":
		return true
	}
	return false
}

// At most six missing values are listed.
var allowedHeads = []string{"h-one", "h-two", "h-three", "h-four", "h-five", "h-six", "h-seven", "h-eight"} // want `testgap: allowedHeads: 8 of 8 enumerated values never appear in this package's tests: h-one, h-two, h-three, h-four, h-five, h-six \(\+2 more\)`
