// Package winversiontest lays out Windows executables for tests.
package winversiontest

import "encoding/binary"

// PE lays out an executable with one section, holding ResourceSection(blob).
func PE(magic uint16, blob []byte, rawSize uint32) []byte {
	const peOff, secVA = 64, 0x5000
	ddOff := 112
	if magic == 0x10b {
		ddOff = 96
	}
	optSize := ddOff + 16*8
	sec := ResourceSection(blob, secVA)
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

// ResourceSection lays out a three-level resource tree (type 16, name 1,
// language 0x409) and the version blob as the linker does, mapped at secVA.
func ResourceSection(blob []byte, secVA uint32) []byte {
	dir := func(entryName, target uint32) []byte {
		b := make([]byte, 16, 24)
		binary.LittleEndian.PutUint16(b[14:], 1) // one ID entry
		b = binary.LittleEndian.AppendUint32(b, entryName)
		b = binary.LittleEndian.AppendUint32(b, target)
		return b
	}
	// type dir at 0, name dir at 24, lang dir at 48, data entry at 72,
	// blob at 88.
	sec := dir(16, 0x80000000|24)
	sec = append(sec, dir(1, 0x80000000|48)...)
	sec = append(sec, dir(0x409, 72)...)
	sec = binary.LittleEndian.AppendUint32(sec, secVA+88)
	sec = binary.LittleEndian.AppendUint32(sec, uint32(len(blob)))
	sec = append(sec, make([]byte, 8)...)
	return append(sec, blob...)
}
