// Package reservedkey names the object keys the runtime kernel refuses to write, so Go refuses them before render.
package reservedkey

// Is reports whether name is __proto__, constructor or prototype, a key the runtime never writes.
func Is(name string) bool {
	return name == "__proto__" || name == "constructor" || name == "prototype"
}
