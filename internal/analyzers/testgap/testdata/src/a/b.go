package a

// A validator-named function counts whatever its switch returns.
func scriptableKind(ext string) string { // want `testgap: scriptableKind: 2 of 2 enumerated values never appear in this package's tests: js, mjs`
	switch ext {
	case "js":
		return "script"
	case "mjs":
		return "module"
	}
	return ""
}

var dynamicExt = "bat"

// A slice with one non-literal element is skipped whole.
var denyExts = []string{"exe", dynamicExt}

// Coverage ignores case.
var allowedTypes = []string{"Image/PNG"}
