#!/usr/bin/env python3
"""Convert a GoFastr Audit S1 Q8_0 GGUF v2/v3 file into a hybrid Q4_0 GGUF file.

Keeps ``token_embd.weight`` (and ``output.weight`` if present) in Q8_0 and all
1D norm tensors in F32, while quantizing 2D transformer layer weights
(``blk.*.weight``) from Q8_0 to GGML Q4_0 (32 values per 18-byte block with
split-half nibble packing).

This produces a ~40% smaller, faster pure-Go GGUF without compiling llama.cpp.
"""

from __future__ import annotations

import argparse
import hashlib
import struct
import sys
from pathlib import Path
from typing import Any

import numpy as np

GGUF_MAGIC = b"GGUF"
GGUF_ALIGN = 32

GGML_TYPE_F32 = 0
GGML_TYPE_F16 = 1
GGML_TYPE_Q4_0 = 2
GGML_TYPE_Q8_0 = 8

Q4_BLOCK_SIZE = 32
Q4_BLOCK_BYTES = 18
Q8_BLOCK_SIZE = 32
Q8_BLOCK_BYTES = 34

VAL_UINT8 = 0
VAL_INT8 = 1
VAL_UINT16 = 2
VAL_INT16 = 3
VAL_UINT32 = 4
VAL_INT32 = 5
VAL_FLOAT32 = 6
VAL_BOOL = 7
VAL_STRING = 8
VAL_ARRAY = 9
VAL_UINT64 = 10
VAL_INT64 = 11
VAL_FLOAT64 = 12


_INT_STRUCTS = {
    VAL_UINT8: "<B",
    VAL_INT8: "<b",
    VAL_UINT16: "<H",
    VAL_INT16: "<h",
    VAL_UINT32: "<I",
    VAL_INT32: "<i",
    VAL_UINT64: "<Q",
    VAL_INT64: "<q",
}


def _align_up(value: int, alignment: int) -> int:
    if alignment <= 1:
        return value
    rem = value % alignment
    return value if rem == 0 else value + (alignment - rem)


def _read_exact(f, n: int) -> bytes:
    b = f.read(n)
    if len(b) != n:
        raise EOFError(f"unexpected EOF: wanted {n}, got {len(b)}")
    return b


def _read_str(f) -> bytes:
    (n,) = struct.unpack("<Q", _read_exact(f, 8))
    return _read_exact(f, n)


def _skip_value(f, vtype: int) -> None:
    fixed = {
        VAL_UINT8: 1,
        VAL_INT8: 1,
        VAL_BOOL: 1,
        VAL_UINT16: 2,
        VAL_INT16: 2,
        VAL_UINT32: 4,
        VAL_INT32: 4,
        VAL_FLOAT32: 4,
        VAL_UINT64: 8,
        VAL_INT64: 8,
        VAL_FLOAT64: 8,
    }
    if vtype in fixed:
        _read_exact(f, fixed[vtype])
    elif vtype == VAL_STRING:
        _read_str(f)
    elif vtype == VAL_ARRAY:
        elem_type, count = struct.unpack("<IQ", _read_exact(f, 12))
        if elem_type in fixed:
            _read_exact(f, fixed[elem_type] * count)
        else:
            for _ in range(count):
                _skip_value(f, elem_type)
    else:
        raise ValueError(f"unsupported GGUF value type {vtype}")


def _tensor_nbytes(dims: list[int], ttype: int) -> int:
    nelem = 1
    for d in dims:
        nelem *= d
    if ttype == GGML_TYPE_F32:
        return nelem * 4
    if ttype == GGML_TYPE_F16:
        return nelem * 2
    if ttype == GGML_TYPE_Q8_0:
        if dims[0] % Q8_BLOCK_SIZE != 0:
            raise ValueError(f"Q8_0 inner dim {dims[0]} not divisible by 32")
        return (nelem // Q8_BLOCK_SIZE) * Q8_BLOCK_BYTES
    if ttype == GGML_TYPE_Q4_0:
        if dims[0] % Q4_BLOCK_SIZE != 0:
            raise ValueError(f"Q4_0 inner dim {dims[0]} not divisible by 32")
        return (nelem // Q4_BLOCK_SIZE) * Q4_BLOCK_BYTES
    raise ValueError(f"unsupported tensor type {ttype}")


def q8_0_to_q4_0_bytes(q8_raw: bytes) -> bytes:
    """Dequantize Q8_0 blocks to float32 and requantize to GGML Q4_0 blocks."""
    n_blocks = len(q8_raw) // Q8_BLOCK_BYTES
    if n_blocks * Q8_BLOCK_BYTES != len(q8_raw):
        raise ValueError(f"Q8_0 byte length {len(q8_raw)} not divisible by 34")

    raw = np.frombuffer(q8_raw, dtype=np.uint8).reshape(n_blocks, Q8_BLOCK_BYTES)
    scales_f16 = raw[:, :2].copy().view(np.float16).reshape(n_blocks, 1)
    scales = scales_f16.astype(np.float32)
    quants = raw[:, 2:].view(np.int8).astype(np.float32)
    vals = quants * scales  # shape: (n_blocks, 32)

    # Exact llama.cpp quantize_row_q4_0_ref formula:
    # Find the element with largest absolute magnitude (preserving sign),
    # set d = max_signed / -8.0, then quantize via clamp(trunc(v/d + 8.5), 0, 15).
    idx = np.argmax(np.abs(vals), axis=1)
    max_signed = vals[np.arange(n_blocks), idx].reshape(n_blocks, 1)
    d = max_signed / -8.0
    inv_d = np.where(d != 0, 1.0 / d, 0.0)
    q = np.trunc(vals * inv_d + 8.5).astype(np.int32)
    q = np.clip(q, 0, 15)
    q_u8 = q.astype(np.uint8)

    # Split-half packing: byte j holds low nibble q[j] (0..15) and high nibble q[j+16] (16..31).
    packed = (q_u8[:, :16] & 0x0F) | ((q_u8[:, 16:] & 0x0F) << 4)
    out = np.empty((n_blocks, Q4_BLOCK_BYTES), dtype=np.uint8)
    out[:, :2] = d.astype(np.float16).view(np.uint8).reshape(n_blocks, 2)
    out[:, 2:] = packed
    return out.tobytes()


def convert_q8_to_hybrid_q4(src_path: Path, dst_path: Path, keep_embd_q8: bool = True) -> dict[str, Any]:
    with src_path.open("rb") as f:
        magic = _read_exact(f, 4)
        if magic != GGUF_MAGIC:
            raise ValueError(f"{src_path} is not a GGUF file")
        version, n_tensors, n_kv = struct.unpack("<IQQ", _read_exact(f, 20))
        if version not in (2, 3):
            raise ValueError(f"unsupported GGUF version {version}")

        alignment = GGUF_ALIGN
        kv_start = f.tell()
        for _ in range(n_kv):
            key = _read_str(f)
            (vtype,) = struct.unpack("<I", _read_exact(f, 4))
            if key == b"general.alignment" and vtype in _INT_STRUCTS:
                fmt = _INT_STRUCTS[vtype]
                (val,) = struct.unpack(fmt, _read_exact(f, struct.calcsize(fmt)))
                if val > 0:
                    alignment = int(val)
            else:
                _skip_value(f, vtype)
        kv_end = f.tell()
        f.seek(kv_start)
        kv_raw = _read_exact(f, kv_end - kv_start)

        tensors = []
        for _ in range(n_tensors):
            name = _read_str(f).decode("utf-8")
            (ndims,) = struct.unpack("<I", _read_exact(f, 4))
            dims = list(struct.unpack(f"<{ndims}Q", _read_exact(f, 8 * ndims)))
            ttype, offset = struct.unpack("<IQ", _read_exact(f, 12))
            tensors.append((name, dims, ttype, offset))

        data_start = _align_up(f.tell(), alignment)

        new_tensors = []
        converted = 0
        kept = 0
        out_chunks: list[bytes] = []
        out_offset = 0

        for name, dims, ttype, offset in tensors:
            nbytes = _tensor_nbytes(dims, ttype)
            f.seek(data_start + offset)
            blob = _read_exact(f, nbytes)

            should_q4 = (
                ttype == GGML_TYPE_Q8_0
                and len(dims) == 2
                and (not keep_embd_q8 or name not in ("token_embd.weight", "output.weight"))
            )
            if should_q4:
                blob = q8_0_to_q4_0_bytes(blob)
                new_type = GGML_TYPE_Q4_0
                converted += 1
            else:
                new_type = ttype
                kept += 1

            aligned_offset = _align_up(out_offset, alignment)
            if aligned_offset > out_offset:
                out_chunks.append(b"\x00" * (aligned_offset - out_offset))
                out_offset = aligned_offset
            new_tensors.append((name, dims, new_type, out_offset))
            out_chunks.append(blob)
            out_offset += len(blob)

    dst_path.parent.mkdir(parents=True, exist_ok=True)
    header = bytearray()
    header += GGUF_MAGIC
    header += struct.pack("<IQQ", version, len(new_tensors), n_kv)
    header += kv_raw
    for name, dims, ttype, offset in new_tensors:
        nb = name.encode("utf-8")
        header += struct.pack("<Q", len(nb)) + nb
        header += struct.pack("<I", len(dims))
        header += struct.pack(f"<{len(dims)}Q", *dims)
        header += struct.pack("<IQ", ttype, offset)
    aligned_header = _align_up(len(header), alignment)
    if aligned_header > len(header):
        header += b"\x00" * (aligned_header - len(header))

    h = hashlib.sha256()
    with dst_path.open("wb") as out:
        out.write(header)
        h.update(header)
        for chunk in out_chunks:
            out.write(chunk)
            h.update(chunk)

    return {
        "src_bytes": src_path.stat().st_size,
        "dst_bytes": dst_path.stat().st_size,
        "converted_q4_tensors": converted,
        "kept_tensors": kept,
        "sha256": h.hexdigest(),
    }


def main() -> int:
    ap = argparse.ArgumentParser(description="Convert Q8_0 GGUF to hybrid Q4_0 GGUF")
    ap.add_argument("src", type=Path)
    ap.add_argument("dst", type=Path)
    ap.add_argument("--quantize-embd", action="store_true", help="Also quantize token_embd.weight to Q4_0")
    args = ap.parse_args()
    info = convert_q8_to_hybrid_q4(args.src, args.dst, keep_embd_q8=not args.quantize_embd)
    print(
        f"Wrote {args.dst} ({info['dst_bytes'] / (1024*1024):.1f} MB vs "
        f"{info['src_bytes'] / (1024*1024):.1f} MB, "
        f"{info['converted_q4_tensors']} Q4_0 tensors, {info['kept_tensors']} kept, "
        f"sha256={info['sha256']})"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
