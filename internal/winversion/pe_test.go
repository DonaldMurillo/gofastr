package winversion

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

// fakePE lays out a DOS stub, a PE header with one optional header of
// the given magic, and one section holding rsrcSection(blob).
func fakePE(magic uint16, blob []byte, rawSize uint32) []byte {
	const peOff, secVA = 64, 0x5000
	ddOff := 112
	if magic == 0x10b {
		ddOff = 96
	}
	optSize := ddOff + 16*8
	sec := rsrcSection(blob, secVA)
	if rawSize == 0 {
		rawSize = uint32(len(sec))
	}
	rawPtr := uint32(peOff + 24 + optSize + 40)
	b := make([]byte, peOff)
	b[0], b[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(b[0x3c:], peOff)
	hdr := make([]byte, 24)
	copy(hdr, "PE\x00\x00")
	binary.LittleEndian.PutUint16(hdr[6:], 1)
	binary.LittleEndian.PutUint16(hdr[20:], uint16(optSize))
	b = append(b, hdr...)
	opt := make([]byte, optSize)
	binary.LittleEndian.PutUint16(opt, magic)
	binary.LittleEndian.PutUint32(opt[ddOff-4:], 16)
	binary.LittleEndian.PutUint32(opt[ddOff+16:], secVA)
	binary.LittleEndian.PutUint32(opt[ddOff+20:], uint32(len(sec)))
	b = append(b, opt...)
	sh := make([]byte, 40)
	copy(sh, ".rsrc")
	binary.LittleEndian.PutUint32(sh[8:], uint32(len(sec)))
	binary.LittleEndian.PutUint32(sh[12:], secVA)
	binary.LittleEndian.PutUint32(sh[16:], rawSize)
	binary.LittleEndian.PutUint32(sh[20:], rawPtr)
	b = append(b, sh...)
	return append(b, sec...)
}

func TestReadFindsTheVersionInPE32AndPE32Plus(t *testing.T) {
	for _, magic := range []uint16{0x10b, 0x20b} {
		strs, err := read(bytes.NewReader(fakePE(magic, Render(testInfo()), 0)))
		if err != nil {
			t.Fatalf("magic %#x: %v", magic, err)
		}
		if strs[KeyAppID] != "dev.gofastr.notes" {
			t.Fatalf("magic %#x: app ID = %q", magic, strs[KeyAppID])
		}
	}
}

func TestReadRefusesAnOversizedResourceSection(t *testing.T) {
	_, err := read(bytes.NewReader(fakePE(0x20b, Render(testInfo()), maxResourceSection+1)))
	if !errors.Is(err, ErrNoVersion) || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want the section refused as too large", err)
	}
}

func TestFindVersionSkipsANamedEntry(t *testing.T) {
	const secVA = 0x5000
	sec := rsrcSection(Render(testInfo()), secVA)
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
