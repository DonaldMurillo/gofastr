package upload

import (
	"errors"
	"strings"
	"testing"
)

// A client filename ending in a dot or a space is stored, not refused with a 500.
func TestHandlerStoresTrailingDotNames(t *testing.T) {
	store := newTestLocalStorage(t, tmpDir(t))
	h := Handler(Config{Storage: store})
	for _, name := range []string{"report.", "notes .", "foo. ", "a.b. .", "x.txt..."} {
		meta := postNamedFile(t, h, name, "body")
		if ok, err := store.Exists(t.Context(), meta.Key); err != nil || !ok {
			t.Errorf("upload %q: key %q not stored (exists %v, err %v)", name, meta.Key, ok, err)
		}
	}
}

// Every key UniqueFilename mints is one LocalStorage.Save accepts.
func TestUniqueFilenameMintsWritableKeys(t *testing.T) {
	long := strings.Repeat("b ", 200)
	names := []string{
		"", ".", "..", "...", " ", ". .", "report.", "notes .", "foo. ", "a.b. .", "x.txt...",
		"con", "CON.txt", "con.tar.gz", "aux.", "Nul .txt", "com1.a.b", "lpt9.x.y.z", "prn.", "aux.php.jpg",
		"a:b.txt", "c:\\x\\con.txt", "\\\\server\\share\\nul.png", "dir/aux.d.e", "\x00\x1f\x7f.png",
		"report.\u200b", "x. \u3000", "name.\u00a0", "shell.php.", "trail .",
		"a." + long, "a." + long + "c", strings.Repeat("c", 300) + ".", strings.Repeat("d ", 200) + ".png",
		"con." + strings.Repeat("e", 300), "日本." + strings.Repeat(" ", 10),
	}
	for _, name := range names {
		for range 3 {
			key := UniqueFilename(name)
			if err := checkWritableKey(key); err != nil {
				t.Errorf("UniqueFilename(%q) = %q: %v", name, key, err)
			}
			if _, err := sanitizeKey(key); err != nil {
				t.Errorf("UniqueFilename(%q) = %q: %v", name, key, err)
			}
			if len(key) > MaxFilenameBytes {
				t.Errorf("UniqueFilename(%q) = %d bytes, want <= %d", name, len(key), MaxFilenameBytes)
			}
		}
	}
}

// CheckKeySegment accepts exactly the one-component keys Save accepts.
func TestCheckKeySegment(t *testing.T) {
	for _, tc := range []struct {
		segment string
		ok      bool
	}{
		{"posts", true}, {"con_", true}, {"console", true}, {"a.b", true},
		{"", false}, {"a/b", false}, {`a\b`, false}, {"a\x01", false}, {"a\x7f", false},
		{"a:b", false}, {"a.", false}, {"a ", false}, {".", false},
		{"con", false}, {"Aux.txt", false}, {"LPT9", false},
	} {
		err := CheckKeySegment(tc.segment)
		if (err == nil) != tc.ok {
			t.Errorf("CheckKeySegment(%q) = %v, want ok %v", tc.segment, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidKey) {
			t.Errorf("CheckKeySegment(%q) = %v, want ErrInvalidKey", tc.segment, err)
		}
		if tc.ok {
			if err := checkWritableKey(tc.segment); err != nil {
				t.Errorf("checkWritableKey(%q) = %v, CheckKeySegment accepted it", tc.segment, err)
			}
		}
	}
}
