// Package auditgguf implements a pure-Go GGUF v2/v3 inference engine for local GoFastr S1 auditing.
package auditgguf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

const (
	ggufMagic      = "GGUF"
	ggufDefaultAln = uint64(32)

	GGMLTypeF32  uint32 = 0
	GGMLTypeQ4_0 uint32 = 2
	GGMLTypeQ8_0 uint32 = 8

	q8BlockSize  = 32
	q8BlockBytes = 34
	q4BlockSize  = 32
	q4BlockBytes = 18
)

const (
	ggufValUint8   uint32 = 0
	ggufValInt8    uint32 = 1
	ggufValUint16  uint32 = 2
	ggufValInt16   uint32 = 3
	ggufValUint32  uint32 = 4
	ggufValInt32   uint32 = 5
	ggufValFloat32 uint32 = 6
	ggufValBool    uint32 = 7
	ggufValString  uint32 = 8
	ggufValArray   uint32 = 9
	ggufValUint64  uint32 = 10
	ggufValInt64   uint32 = 11
	ggufValFloat64 uint32 = 12
)

// TensorInfo describes one named tensor inside a GGUF file.
type TensorInfo struct {
	Name   string
	Dims   []uint64
	Type   uint32
	Offset uint64
	Data   []byte
}

// GGUFFile holds parsed GGUF v2/v3 metadata and tensor slices backed by one byte buffer.
type GGUFFile struct {
	Version    uint32
	KV         map[string]any
	Tensors    map[string]TensorInfo
	DataOffset uint64
	raw        []byte
}

// ReadGGUFFile loads and parses a GGUF v2/v3 file from disk.
func ReadGGUFFile(path string) (*GGUFFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read gguf %s: %w", path, err)
	}
	return ParseGGUF(raw)
}

// ParseGGUF parses an in-memory GGUF v2/v3 byte buffer.
func ParseGGUF(raw []byte) (*GGUFFile, error) {
	r, version, nTensors, nKV, err := parseGGUFHeader(raw)
	if err != nil {
		return nil, err
	}
	kv, err := readGGUFKVMap(r, nKV)
	if err != nil {
		return nil, err
	}
	infos, err := readGGUFTensorInfos(r, nTensors)
	if err != nil {
		return nil, err
	}

	alignment := ggufDefaultAln
	if v, ok := kv["general.alignment"]; ok {
		if a, ok := asUint64(v); ok && a > 0 {
			alignment = a
		}
	}
	headerEnd := uint64(len(raw)) - uint64(r.Len())
	dataOffset, err := alignUp(headerEnd, alignment)
	if err != nil {
		return nil, err
	}
	if dataOffset > uint64(len(raw)) {
		return nil, fmt.Errorf("gguf: data offset %d exceeds file size %d", dataOffset, len(raw))
	}

	tensors, err := bindGGUFTensorData(raw, dataOffset, infos)
	if err != nil {
		return nil, err
	}
	return &GGUFFile{
		Version:    version,
		KV:         kv,
		Tensors:    tensors,
		DataOffset: dataOffset,
		raw:        raw,
	}, nil
}

func parseGGUFHeader(raw []byte) (*bytes.Reader, uint32, uint64, uint64, error) {
	if len(raw) < 24 {
		return nil, 0, 0, 0, errors.New("gguf: file too short")
	}
	if string(raw[:4]) != ggufMagic {
		return nil, 0, 0, 0, fmt.Errorf("gguf: invalid magic %q", string(raw[:4]))
	}
	r := bytes.NewReader(raw[4:])

	var version uint32
	var nTensors, nKV uint64
	if err := binary.Read(r, binary.LittleEndian, &version); err != nil {
		return nil, 0, 0, 0, fmt.Errorf("gguf: read version: %w", err)
	}
	if version != 2 && version != 3 {
		return nil, 0, 0, 0, fmt.Errorf("gguf: unsupported version %d (want 2 or 3)", version)
	}
	if err := binary.Read(r, binary.LittleEndian, &nTensors); err != nil {
		return nil, 0, 0, 0, fmt.Errorf("gguf: read tensor count: %w", err)
	}
	if err := binary.Read(r, binary.LittleEndian, &nKV); err != nil {
		return nil, 0, 0, 0, fmt.Errorf("gguf: read kv count: %w", err)
	}
	if nKV > 1<<20 || nTensors > 1<<20 {
		return nil, 0, 0, 0, fmt.Errorf("gguf: implausible header counts (tensors=%d kv=%d)", nTensors, nKV)
	}
	return r, version, nTensors, nKV, nil
}

func readGGUFKVMap(r *bytes.Reader, nKV uint64) (map[string]any, error) {
	kv := make(map[string]any, nKV)
	for i := uint64(0); i < nKV; i++ {
		k, err := readGGUFString(r)
		if err != nil {
			return nil, fmt.Errorf("gguf: read kv key %d: %w", i, err)
		}
		var vtype uint32
		if err := binary.Read(r, binary.LittleEndian, &vtype); err != nil {
			return nil, fmt.Errorf("gguf: read kv type for %q: %w", k, err)
		}
		val, err := readGGUFValue(r, vtype)
		if err != nil {
			return nil, fmt.Errorf("gguf: read kv value for %q: %w", k, err)
		}
		kv[k] = val
	}
	return kv, nil
}

func readGGUFTensorInfos(r *bytes.Reader, nTensors uint64) ([]TensorInfo, error) {
	infos := make([]TensorInfo, nTensors)
	for i := uint64(0); i < nTensors; i++ {
		info, err := readGGUFTensorInfo(r, i)
		if err != nil {
			return nil, err
		}
		infos[i] = info
	}
	return infos, nil
}

func readGGUFTensorInfo(r *bytes.Reader, idx uint64) (TensorInfo, error) {
	name, err := readGGUFString(r)
	if err != nil {
		return TensorInfo{}, fmt.Errorf("gguf: read tensor name %d: %w", idx, err)
	}
	var ndims uint32
	if err := binary.Read(r, binary.LittleEndian, &ndims); err != nil {
		return TensorInfo{}, fmt.Errorf("gguf: read tensor ndims %q: %w", name, err)
	}
	if ndims == 0 || ndims > 4 {
		return TensorInfo{}, fmt.Errorf("gguf: tensor %q has invalid ndims %d", name, ndims)
	}
	dims := make([]uint64, ndims)
	for d := uint32(0); d < ndims; d++ {
		if err := binary.Read(r, binary.LittleEndian, &dims[d]); err != nil {
			return TensorInfo{}, fmt.Errorf("gguf: read tensor dim %q[%d]: %w", name, d, err)
		}
	}
	var ttype uint32
	var offset uint64
	if err := binary.Read(r, binary.LittleEndian, &ttype); err != nil {
		return TensorInfo{}, fmt.Errorf("gguf: read tensor type %q: %w", name, err)
	}
	if err := binary.Read(r, binary.LittleEndian, &offset); err != nil {
		return TensorInfo{}, fmt.Errorf("gguf: read tensor offset %q: %w", name, err)
	}
	return TensorInfo{Name: name, Dims: dims, Type: ttype, Offset: offset}, nil
}

func bindGGUFTensorData(raw []byte, dataOffset uint64, infos []TensorInfo) (map[string]TensorInfo, error) {
	tensors := make(map[string]TensorInfo, len(infos))
	for _, info := range infos {
		byteLen, err := tensorByteSize(info.Dims, info.Type)
		if err != nil {
			return nil, fmt.Errorf("gguf: tensor %q: %w", info.Name, err)
		}
		start := dataOffset + info.Offset
		end := start + byteLen
		if start < dataOffset || end < start || end > uint64(len(raw)) {
			return nil, fmt.Errorf("gguf: tensor %q range [%d:%d] out of bounds (file size %d)", info.Name, start, end, len(raw))
		}
		info.Data = raw[start:end]
		tensors[info.Name] = info
	}
	return tensors, nil
}

func alignUp(v, align uint64) (uint64, error) {
	if align <= 1 {
		return v, nil
	}
	rem := v % align
	if rem == 0 {
		return v, nil
	}
	add := align - rem
	if v > math.MaxUint64-add {
		return 0, errors.New("gguf: alignment overflow")
	}
	return v + add, nil
}

func mulUint64(a, b uint64) (uint64, error) {
	if b != 0 && a > math.MaxUint64/b {
		return 0, errors.New("byte size overflow")
	}
	return a * b, nil
}

func tensorByteSize(dims []uint64, ttype uint32) (uint64, error) {
	if len(dims) == 0 {
		return 0, errors.New("empty dims")
	}
	elems := uint64(1)
	for _, d := range dims {
		if d == 0 {
			return 0, errors.New("zero dimension")
		}
		if elems > math.MaxUint64/d {
			return 0, errors.New("dimension overflow")
		}
		elems *= d
	}
	switch ttype {
	case GGMLTypeF32:
		return mulUint64(elems, 4)
	case GGMLTypeQ4_0:
		if dims[0]%q4BlockSize != 0 {
			return 0, fmt.Errorf("Q4_0 innermost dim %d not divisible by %d", dims[0], q4BlockSize)
		}
		return mulUint64(elems/q4BlockSize, q4BlockBytes)
	case GGMLTypeQ8_0:
		if dims[0]%q8BlockSize != 0 {
			return 0, fmt.Errorf("Q8_0 innermost dim %d not divisible by %d", dims[0], q8BlockSize)
		}
		return mulUint64(elems/q8BlockSize, q8BlockBytes)
	default:
		return 0, fmt.Errorf("unsupported ggml tensor type %d (this pure-Go runner supports F32=0, Q4_0=2, and Q8_0=8)", ttype)
	}
}

func readGGUFString(r *bytes.Reader) (string, error) {
	var n uint64
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return "", err
	}
	if n > uint64(r.Len()) {
		return "", io.ErrUnexpectedEOF
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

func readGGUFValue(r *bytes.Reader, vtype uint32) (any, error) {
	switch vtype {
	case ggufValUint8:
		var v uint8
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValInt8:
		var v int8
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValUint16:
		var v uint16
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValInt16:
		var v int16
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValUint32:
		var v uint32
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValInt32:
		var v int32
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValFloat32:
		var v float32
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValBool:
		var b uint8
		if err := binary.Read(r, binary.LittleEndian, &b); err != nil {
			return false, err
		}
		return b != 0, nil
	case ggufValString:
		return readGGUFString(r)
	case ggufValUint64:
		var v uint64
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValInt64:
		var v int64
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValFloat64:
		var v float64
		return v, binary.Read(r, binary.LittleEndian, &v)
	case ggufValArray:
		return readGGUFArray(r)
	default:
		return nil, fmt.Errorf("unknown gguf value type %d", vtype)
	}
}

func readGGUFArray(r *bytes.Reader) (any, error) {
	var elemType uint32
	var count uint64
	if err := binary.Read(r, binary.LittleEndian, &elemType); err != nil {
		return nil, err
	}
	if err := binary.Read(r, binary.LittleEndian, &count); err != nil {
		return nil, err
	}
	if count > 1<<24 {
		return nil, fmt.Errorf("array length %d too large", count)
	}
	switch elemType {
	case ggufValString:
		return readGGUFStringArray(r, count)
	case ggufValInt32:
		out := make([]int32, count)
		return out, binary.Read(r, binary.LittleEndian, out)
	case ggufValFloat32:
		out := make([]float32, count)
		return out, binary.Read(r, binary.LittleEndian, out)
	default:
		return readGGUFAnyArray(r, elemType, count)
	}
}

func readGGUFStringArray(r *bytes.Reader, count uint64) ([]string, error) {
	out := make([]string, count)
	for i := uint64(0); i < count; i++ {
		s, err := readGGUFString(r)
		if err != nil {
			return nil, err
		}
		out[i] = s
	}
	return out, nil
}

func readGGUFAnyArray(r *bytes.Reader, elemType uint32, count uint64) ([]any, error) {
	out := make([]any, count)
	for i := uint64(0); i < count; i++ {
		v, err := readGGUFValue(r, elemType)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (f *GGUFFile) kvString(key string) (string, bool) {
	v, ok := f.KV[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func (f *GGUFFile) kvInt(key string) (int, bool) {
	v, ok := f.KV[key]
	if !ok {
		return 0, false
	}
	u, ok := asUint64(v)
	if !ok {
		return 0, false
	}
	// A value past int keeps failing the size checks instead of wrapping to a
	// small or negative one.
	return int(min(u, math.MaxInt)), true
}

func (f *GGUFFile) kvFloat32(key string) (float32, bool) {
	v, ok := f.KV[key]
	if !ok {
		return 0, false
	}
	switch x := v.(type) {
	case float32:
		return x, true
	case float64:
		return float32(x), true
	default:
		return 0, false
	}
}

func asUint64(v any) (uint64, bool) {
	switch x := v.(type) {
	case uint8:
		return uint64(x), true
	case uint16:
		return uint64(x), true
	case uint32:
		return uint64(x), true
	case uint64:
		return x, true
	case int8:
		if x >= 0 {
			return uint64(x), true
		}
	case int16:
		if x >= 0 {
			return uint64(x), true
		}
	case int32:
		if x >= 0 {
			return uint64(x), true
		}
	case int64:
		if x >= 0 {
			return uint64(x), true
		}
	}
	return 0, false
}

var f16ToF32Table [65536]float32

func init() {
	for i := 0; i < 65536; i++ {
		f16ToF32Table[i] = float16BitsToFloat32(uint16(i))
	}
}

func float16BitsToFloat32(h uint16) float32 {
	sign := uint32(h>>15) & 1
	exp := uint32(h>>10) & 0x1f
	frac := uint32(h) & 0x3ff

	switch exp {
	case 0:
		if frac == 0 {
			return math.Float32frombits(sign << 31)
		}
		val := float32(frac) * float32(math.Pow(2, -24))
		if sign != 0 {
			return -val
		}
		return val
	case 0x1f:
		if frac == 0 {
			return math.Float32frombits((sign << 31) | 0x7f800000)
		}
		return math.Float32frombits((sign << 31) | 0x7fc00000 | (frac << 13))
	default:
		bits := (sign << 31) | ((exp + 112) << 23) | (frac << 13)
		return math.Float32frombits(bits)
	}
}
