package telemetry

import (
	"encoding/base64"
	"encoding/binary"
	"math"
	"math/bits"
)

const (
	// hllP = 10 gives 1024 registers (~3.2% standard error, 1 KiB dense).
	hllP       = 10
	hllM       = 1 << hllP
	hllMaxRank = (64 - hllP) + 1
	// alpha_m for m = 1024 (Flajolet et al.)
	hllAlpha     = 0.7213 / (1 + 1.079/float64(hllM))
	hllSparseCap = 96
)

// HLL is a mergeable 10-bit HyperLogLog distinct-count sketch (1024 registers).
type HLL struct {
	regs   []uint8
	sparse map[uint16]uint8
}

// Add folds a pre-hashed 64-bit digest into the sketch.
func (h *HLL) Add(hash uint64) {
	idx := uint16(hash >> (64 - hllP))
	rem := hash << hllP
	rho := uint8(bits.LeadingZeros64(rem)) + 1
	if rem == 0 {
		rho = (64 - hllP) + 1
	}
	h.set(idx, rho)
}

func (h *HLL) set(idx uint16, rho uint8) {
	if rho == 0 {
		return
	}
	if h.regs != nil {
		if rho > h.regs[idx] {
			h.regs[idx] = rho
		}
		return
	}
	if h.sparse == nil {
		h.sparse = make(map[uint16]uint8, 8)
	}
	if rho > h.sparse[idx] {
		h.sparse[idx] = rho
	}
	if len(h.sparse) > hllSparseCap {
		h.promote()
	}
}

func (h *HLL) promote() {
	if h.regs != nil {
		return
	}
	h.regs = make([]uint8, hllM)
	for idx, rho := range h.sparse {
		h.regs[idx] = rho
	}
	h.sparse = nil
}

// Empty reports whether no items have been added.
func (h *HLL) Empty() bool {
	return h == nil || (len(h.regs) == 0 && len(h.sparse) == 0)
}

// Merge folds other into h.
func (h *HLL) Merge(other *HLL) {
	if other == nil || other.Empty() {
		return
	}
	if other.regs != nil {
		h.promote()
		for i, v := range other.regs {
			if v > h.regs[i] {
				h.regs[i] = v
			}
		}
		return
	}
	for idx, v := range other.sparse {
		h.set(idx, v)
	}
}

// Count returns the estimated distinct cardinality.
func (h *HLL) Count() int64 {
	if h == nil || h.Empty() {
		return 0
	}
	var sum float64
	zeros := 0
	if h.regs != nil {
		for _, v := range h.regs {
			if v == 0 {
				zeros++
				sum += 1.0
			} else {
				sum += math.Ldexp(1.0, -int(v))
			}
		}
	} else {
		zeros = hllM - len(h.sparse)
		sum = float64(zeros)
		for _, v := range h.sparse {
			sum += math.Ldexp(1.0, -int(v))
		}
	}
	est := hllAlpha * float64(hllM*hllM) / sum
	// Small-range linear counting correction.
	if est <= 2.5*float64(hllM) && zeros > 0 {
		est = float64(hllM) * math.Log(float64(hllM)/float64(zeros))
	}
	return int64(math.Round(est))
}

// Encode serializes h into compact base64 (version byte + sparse pairs or dense regs).
func (h *HLL) Encode() string {
	if h == nil || h.Empty() {
		return ""
	}
	if h.regs != nil {
		buf := make([]byte, 1+hllM)
		buf[0] = 2 // dense
		copy(buf[1:], h.regs)
		return base64.RawStdEncoding.EncodeToString(buf)
	}
	buf := make([]byte, 1+len(h.sparse)*3)
	buf[0] = 1 // sparse: (uint16 idx, uint8 rho)
	off := 1
	for idx, rho := range h.sparse {
		binary.LittleEndian.PutUint16(buf[off:], idx)
		buf[off+2] = rho
		off += 3
	}
	return base64.RawStdEncoding.EncodeToString(buf)
}

// DecodeHLL decodes a sketch written by Encode. Invalid input returns an empty HLL.
func DecodeHLL(s string) *HLL {
	if s == "" {
		return nil
	}
	b, err := base64.RawStdEncoding.DecodeString(s)
	if err != nil || len(b) < 2 {
		return nil
	}
	switch b[0] {
	case 1:
		return decodeSparseHLL(b[1:])
	case 2:
		return decodeDenseHLL(b[1:])
	default:
		return nil
	}
}

func decodeSparseHLL(rem []byte) *HLL {
	if len(rem)%3 != 0 {
		return nil
	}
	h := &HLL{sparse: make(map[uint16]uint8, len(rem)/3)}
	for i := 0; i < len(rem); i += 3 {
		idx := binary.LittleEndian.Uint16(rem[i:])
		rho := rem[i+2]
		if idx >= hllM || rho == 0 || rho > hllMaxRank {
			return nil
		}
		if rho > h.sparse[idx] {
			h.sparse[idx] = rho
		}
	}
	if len(h.sparse) > hllSparseCap {
		h.promote()
	}
	return h
}

func decodeDenseHLL(rem []byte) *HLL {
	if len(rem) != hllM {
		return nil
	}
	for _, rho := range rem {
		if rho > hllMaxRank {
			return nil
		}
	}
	h := &HLL{regs: make([]uint8, hllM)}
	copy(h.regs, rem)
	return h
}

// Clone returns an independent copy of h.
func (h *HLL) Clone() *HLL {
	if h == nil || h.Empty() {
		return nil
	}
	cp := &HLL{}
	if h.regs != nil {
		cp.regs = make([]uint8, hllM)
		copy(cp.regs, h.regs)
		return cp
	}
	cp.sparse = make(map[uint16]uint8, len(h.sparse))
	for k, v := range h.sparse {
		cp.sparse[k] = v
	}
	return cp
}

const (
	seenBloomGenBytes = 128 << 10
	seenBloomBytes    = 2 * seenBloomGenBytes
	bloomGenBits      = uint64(seenBloomGenBytes) * 8
	bloomRotateBits   = int(bloomGenBits * 2 / 5)
	anonBloomBytes    = 32 << 10
	anonBloomBits     = uint64(anonBloomBytes) * 8
)

// SeenBloom is a 256 KiB two-generation sliding Bloom filter (4 hashes) rotating at 40% fill.
type SeenBloom struct {
	active     [seenBloomGenBytes]byte
	prev       [seenBloomGenBytes]byte
	activeBits int
}

// TestAndAdd reports whether h1/h2 was unseen in both generations and adds it to active.
func (b *SeenBloom) TestAndAdd(h1, h2 uint64) (isNew bool) {
	isNew, _ = b.Touch(h1, h2)
	return isNew
}

// Touch adds h1/h2 to active and reports whether it was unseen (isNew) and whether active changed (promoted).
func (b *SeenBloom) Touch(h1, h2 uint64) (isNew, promoted bool) {
	inPrev := true
	inActive := true
	for i := range uint64(4) {
		pos := (h1 + i*h2) % bloomGenBits
		mask := byte(1 << (pos & 7))
		idx := pos >> 3
		if b.prev[idx]&mask == 0 {
			inPrev = false
		}
		if b.active[idx]&mask == 0 {
			inActive = false
			b.active[idx] |= mask
			b.activeBits++
		}
	}
	if b.activeBits > bloomRotateBits {
		b.prev = b.active
		clear(b.active[:])
		b.activeBits = 0
	}
	return !inActive && !inPrev, !inActive
}

// AnonBloom is a daily RAM-only 32 KiB Bloom filter deduplicating new anonymous visitors.
type AnonBloom struct {
	bits [anonBloomBytes]byte
}

// TestAndAdd reports whether h1/h2 was unseen today and marks it seen.
func (a *AnonBloom) TestAndAdd(h1, h2 uint64) bool {
	seen := true
	for i := range uint64(4) {
		pos := (h1 + i*h2) % anonBloomBits
		mask := byte(1 << (pos & 7))
		idx := pos >> 3
		if a.bits[idx]&mask == 0 {
			seen = false
			a.bits[idx] |= mask
		}
	}
	return !seen
}

// Clear resets the daily anonymous filter.
func (a *AnonBloom) Clear() { clear(a.bits[:]) }

// Bytes returns the raw 256 KiB two-generation bitset for persistence.
func (b *SeenBloom) Bytes() []byte {
	out := make([]byte, seenBloomBytes)
	copy(out[:seenBloomGenBytes], b.active[:])
	copy(out[seenBloomGenBytes:], b.prev[:])
	return out
}

// Merge ORs other's generations into b and reports whether any bit changed.
func (b *SeenBloom) Merge(other *SeenBloom) (changed bool) {
	if b == nil || other == nil {
		return false
	}
	for i := range b.active {
		if next := b.active[i] | other.active[i]; next != b.active[i] {
			b.activeBits += bits.OnesCount8(next ^ b.active[i])
			b.active[i] = next
			changed = true
		}
		if next := b.prev[i] | other.prev[i]; next != b.prev[i] {
			b.prev[i] = next
			changed = true
		}
	}
	if b.activeBits > bloomRotateBits {
		b.prev = b.active
		clear(b.active[:])
		b.activeBits = 0
		changed = true
	}
	return changed
}

// Load replaces the two-generation bitset if len(p) matches.
func (b *SeenBloom) Load(p []byte) bool {
	if len(p) != seenBloomBytes {
		return false
	}
	copy(b.active[:], p[:seenBloomGenBytes])
	copy(b.prev[:], p[seenBloomGenBytes:])
	b.activeBits = 0
	for _, v := range b.active {
		b.activeBits += bits.OnesCount8(v)
	}
	return true
}
