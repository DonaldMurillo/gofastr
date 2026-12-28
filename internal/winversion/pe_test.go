package winversion

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/winversion/winversiontest"
)

func TestReadFindsTheVersionInPE32AndPE32Plus(t *testing.T) {
	for _, magic := range []uint16{0x10b, 0x20b} {
		strs, err := read(bytes.NewReader(winversiontest.PE(magic, Render(testInfo()), 0)))
		if err != nil {
			t.Fatalf("magic %#x: %v", magic, err)
		}
		if strs[KeyAppID] != "dev.gofastr.notes" {
			t.Fatalf("magic %#x: app ID = %q", magic, strs[KeyAppID])
		}
	}
}

func TestReadRefusesAnOversizedResourceSection(t *testing.T) {
	_, err := read(bytes.NewReader(winversiontest.PE(0x20b, Render(testInfo()), maxResourceSection+1)))
	if !errors.Is(err, ErrNoVersion) || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want the section refused as too large", err)
	}
}

func TestFindVersionSkipsANamedEntry(t *testing.T) {
	const secVA = 0x5000
	sec := winversiontest.ResourceSection(Render(testInfo()), secVA)
	binary.LittleEndian.PutUint32(sec[16:], 0x80000000|rtVersion)
	if _, err := findVersion(sec, secVA, 0); !errors.Is(err, ErrNoVersion) {
		t.Fatalf("a named entry whose offset reads 16 was taken for RT_VERSION: %v", err)
	}
}

func versionInfo(strs ...[]byte) []byte {
	table := block("040904B0", nil, 0, 1, strs...)
	return block("VS_VERSION_INFO", make([]byte, 52), 52, 0, block("StringFileInfo", nil, 0, 1, table))
}

func TestParseStringsKeepsTheFirstOfADuplicateKey(t *testing.T) {
	got, err := ParseStrings(versionInfo(stringEntry("ProductVersion", "1.0"), stringEntry("ProductVersion", "2.0")))
	if err != nil {
		t.Fatal(err)
	}
	if got["ProductVersion"] != "1.0" {
		t.Fatalf("ProductVersion = %q, want the first, 1.0", got["ProductVersion"])
	}
}

func TestParseStringsRefusesAnEmptyTable(t *testing.T) {
	if got, err := ParseStrings(versionInfo()); !errors.Is(err, ErrNoVersion) {
		t.Fatalf("an empty string table parsed as %v, %v", got, err)
	}
}

func TestRenderWritesTheFixedFileVersion(t *testing.T) {
	blob := Render(testInfo())
	i := bytes.Index(blob, binary.LittleEndian.AppendUint32(nil, 0xFEEF04BD))
	if i < 0 || i+24 > len(blob) {
		t.Fatal("no VS_FIXEDFILEINFO in the resource")
	}
	word := func(at int) uint32 { return binary.LittleEndian.Uint32(blob[i+at:]) }
	if word(8) != 1<<16|4 || word(12) != 2<<16 || word(16) != 1<<16|4 || word(20) != 2<<16 {
		t.Fatalf("file and product versions = %#x %#x %#x %#x, want 1.4.2.0", word(8), word(12), word(16), word(20))
	}
}

func TestParseStringsBoundsTheDepth(t *testing.T) {
	deep := block("d", nil, 0, 1)
	for range 3 {
		deep = block("d", nil, 0, 1, deep)
	}
	s := stringEntry("ProductVersion", "1.0")
	s = block("ProductVersion", s[len(s)-8:], 4, 1, deep)
	if _, err := ParseStrings(versionInfo(s)); !errors.Is(err, ErrNoVersion) {
		t.Fatalf("a tree deeper than maxDepth parsed: %v", err)
	}
}

func testInfo() Info {
	return Info{Name: "Notes", ID: "dev.gofastr.notes", Version: "1.4.2", Parts: [4]uint16{1, 4, 2, 0}}
}

func TestRenderParseRoundTrip(t *testing.T) {
	got, err := ParseStrings(Render(testInfo()))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		KeyProductVersion:  "1.4.2",
		KeyAppID:           "dev.gofastr.notes",
		"OriginalFilename": "Notes.exe",
		"Comments":         "Application ID: dev.gofastr.notes",
	} {
		if got[key] != want {
			t.Errorf("%s = %q, want %q", key, got[key], want)
		}
	}
	if sum, ok := got[KeyResources]; ok {
		t.Errorf("%s = %q in a build with no folder", KeyResources, sum)
	}
	info := testInfo()
	info.Resources = "0123abcd"
	if got, err = ParseStrings(Render(info)); err != nil || got[KeyResources] != info.Resources || got[KeyAppID] != info.ID {
		t.Fatalf("with a folder: %v, %v", got, err)
	}
}

func TestFindVersionWalksTheResourceTree(t *testing.T) {
	const secVA = 0x5000
	blob := Render(testInfo())
	found, err := findVersion(winversiontest.ResourceSection(blob, secVA), secVA, 0)
	if err != nil {
		t.Fatal(err)
	}
	strs, err := ParseStrings(found)
	if err != nil {
		t.Fatal(err)
	}
	if strs[KeyAppID] != "dev.gofastr.notes" {
		t.Fatalf("app ID = %q", strs[KeyAppID])
	}
}

func TestFindVersionRefusesOutOfRangeData(t *testing.T) {
	const secVA = 0x5000
	sec := winversiontest.ResourceSection(Render(testInfo()), secVA)
	// Point the data entry past the section.
	binary.LittleEndian.PutUint32(sec[72:], secVA+uint32(len(sec)))
	if _, err := findVersion(sec, secVA, 0); !errors.Is(err, ErrNoVersion) {
		t.Fatalf("out-of-range data entry: err = %v, want ErrNoVersion", err)
	}
	// An RVA below the section must not wrap around.
	binary.LittleEndian.PutUint32(sec[72:], secVA-4)
	if _, err := findVersion(sec, secVA, 0); !errors.Is(err, ErrNoVersion) {
		t.Fatalf("data entry below the section: err = %v, want ErrNoVersion", err)
	}
}

func TestFindVersionWithoutVersionType(t *testing.T) {
	const secVA = 0x5000
	sec := winversiontest.ResourceSection(Render(testInfo()), secVA)
	binary.LittleEndian.PutUint32(sec[16:], 3) // RT_ICON, not RT_VERSION
	if _, err := findVersion(sec, secVA, 0); !errors.Is(err, ErrNoVersion) {
		t.Fatalf("err = %v, want ErrNoVersion", err)
	}
}

// Every truncation and every single-byte corruption of a valid blob
// must come back as data or ErrNoVersion, never a panic.
func TestParseStringsSurvivesDamage(t *testing.T) {
	blob := Render(testInfo())
	for n := range len(blob) {
		if _, err := ParseStrings(blob[:n]); err == nil && n < 6 {
			t.Fatalf("a %d-byte blob parsed", n)
		}
	}
	for i := range len(blob) {
		for _, v := range []byte{0x00, 0xff, 0x7f} {
			damaged := append([]byte(nil), blob...)
			damaged[i] = v
			_, _ = ParseStrings(damaged)
		}
	}
}

func TestParseStringsRefusesOtherRoots(t *testing.T) {
	blob := block("NOT_VERSION_INFO", nil, 0, 0)
	if _, err := ParseStrings(blob); !errors.Is(err, ErrNoVersion) {
		t.Fatalf("err = %v, want ErrNoVersion", err)
	}
}

func FuzzParseStrings(f *testing.F) {
	f.Add(Render(testInfo()))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseStrings(data)
		_, _ = findVersion(data, 0x1000, 0)
	})
}

func TestParseStringsRefusesMalformedTextValues(t *testing.T) {
	hi := []byte{'h', 0, 'i', 0} // UTF-16LE "hi" without its NUL
	build := func(words uint16) []byte {
		str := block("FileDescription", hi, words, 1)
		table := block("040904B0", nil, 0, 1, str)
		sfi := block("StringFileInfo", nil, 0, 1, table)
		return block("VS_VERSION_INFO", make([]byte, 52), 52, 0, sfi)
	}
	// The declared size runs past the block end.
	if _, err := ParseStrings(build(100)); !errors.Is(err, ErrNoVersion) {
		t.Errorf("a value longer than its block parsed: %v", err)
	}
	// The text never ends in a NUL within its declared size.
	if _, err := ParseStrings(build(2)); !errors.Is(err, ErrNoVersion) {
		t.Errorf("an unterminated text value parsed: %v", err)
	}
}
