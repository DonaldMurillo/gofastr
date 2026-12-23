package winversion

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/winversion/winversiontest"
)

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
