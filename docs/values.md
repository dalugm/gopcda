# OPC DA value types

[README](../README.md) · [Go guide](usage.md) · [CLI write types](cli.md#write)

`ReadResult.Variant` is an `opcda.Variant`. After checking the read error and
quality, use `v := result.Variant` to access both parts of the sample.

| Field | Meaning |
| --- | --- |
| `v.Type` | VARTYPE returned by this read, including array and BYREF flags |
| `v.Value` | Decoded Go payload |
| `Item.CanonicalType` | Point type advertised at registration, which can differ from `v.Type` |

`Variant.Type`, `Array.ElementType`, `Item.CanonicalType` and
`ItemProperty.DataType` all use `opcda.VariantType`. Compare it directly with
constants such as `opcda.VTInt`. Use `v.Type.IsArray()` and `v.Type.IsByRef()`
to check the flags independently. Both can be set on the same value.

`v.Type.String()` returns a name such as `VT_BYREF | VT_ARRAY | VT_R4`.
Use `uint16(v.Type)` for the numeric code, including when formatting it in
hexadecimal. JSON encoding of `Variant.Type` retains the numeric code.

`ItemProperty.DataType` is the advertised property type. `ItemProperty.Variant`
preserves the type and value actually returned. For example, property 1
can contain a `VT_I2` value of `4`, identifying a `VT_R4` point.

## Type mapping

These mappings apply to single-item and group I/O. In the table, Go types
such as `Currency` and constants such as `VTR8` belong to `opcda`. Use the
named constants from [vartype.go](../vartype.go) in application code.

| Automation type | Code | Payload (`v.Value`) | Write requirements |
| --- | --- | --- | --- |
| `VT_EMPTY` | `0x0000` | `nil` | `Variant{Type: VTEmpty}` |
| `VT_NULL` | `0x0001` | `nil` | `Variant{Type: VTNull}` |
| `VT_I1` / `VT_UI1` | `0x0010` / `0x0011` | `int8` / `uint8` | Same |
| `VT_I2` / `VT_UI2` | `0x0002` / `0x0012` | `int16` / `uint16` | Same |
| `VT_I4` / `VT_UI4` | `0x0003` / `0x0013` | `int32` / `uint32` | Same |
| `VT_I8` / `VT_UI8` | `0x0014` / `0x0015` | `int64` / `uint64` | Same |
| `VT_INT` / `VT_UINT` | `0x0016` / `0x0017` | `int32` / `uint32` | Set `Type` to `VTInt` or `VTUint` |
| `VT_R4` / `VT_R8` | `0x0004` / `0x0005` | `float32` / `float64` | Finite values of the same type |
| `VT_CY` | `0x0006` | `Currency` | Same |
| `VT_DATE` | `0x0007` | `time.Time` | Same |
| `VT_BSTR` | `0x0008` | `string` | Valid UTF-8 string |
| `VT_ERROR` | `0x000A` | `ErrorCode` | Same |
| `VT_BOOL` | `0x000B` | `bool` | Same |
| `VT_DECIMAL` | `0x000E` | `Decimal` | Same |
| `VT_ARRAY` flag | `0x2000` | `Array` | Combine `VTArray` with the element type |
| `VT_BYREF` flag | `0x4000` | Snapshot of the target | `Variant` with the flag set |
| `VT_VARIANT` | `0x000C` | `Variant` inside an array or BYREF wrapper | Same contexts only |
| `VT_DISPATCH` / `VT_UNKNOWN` / `VT_RECORD` | `0x0009` / `0x000D` / `0x0024` | Unsupported value error | Unsupported |

## Choosing a write type

Pass an `opcda.Variant` to `Server.WriteItem` or set `WriteRequest.Variant`
for each entry in `Group.WriteItems`. The client validates the payload against
the specified type before sending it. The server decides whether to accept
conversions to the target's canonical type.

Both `VT_I4` and `VT_INT` carry `int32`. Use `opcda.Variant{Type: opcda.VTI4,
Value: int32(42)}` for the first or `opcda.Variant{Type: opcda.VTInt,
Value: int32(42)}` for the second. Convert Go `int` and `uint` to an explicit
width. The zero value `opcda.Variant{}` requests `VT_EMPTY`.

- **Strings.** The client encodes UTF-8 as UTF-16. An empty string writes
  an empty BSTR. Embedded NULs in BSTR values are allowed. ItemIDs have
  [stricter rules](usage.md#browsing).
- **Numbers.** Preserve integer widths downstream, especially for `uint64`.
  `Currency` stores an `int64` in units of 1/10,000. `Decimal` stores a 96-bit
  coefficient, sign and scale from 0 to 28. Both encode as exact decimal
  strings in JSON.
- **Dates.** `VT_DATE` carries no timezone. The library uses UTC for the
  returned wall time and normalizes writes to UTC. Apply any server-specific
  offset in your application. Supported years are 100 through 9999, with
  millisecond precision. A read's [source timestamp](usage.md#errors-and-data-quality)
  comes from FILETIME and has different precision.
- **Errors as values.** `ErrorCode` holds a `uint32` data value. Check the
  operation error, per-item error and sample quality separately.

```go
amount := opcda.Variant{Type: opcda.VTDecimal, Value: opcda.Decimal{Lo: 12345, Scale: 2}}
price := opcda.Variant{Type: opcda.VTCY, Value: opcda.Currency(1234500)}
```

## Variants and references

`VT_EMPTY` and `VT_NULL` both carry a nil payload. Compare `v.Type` with
`opcda.VTEmpty` or `opcda.VTNull` to distinguish them. A BYREF read gives a
snapshot. Modifying it has no effect on the server.

A `VT_VARIANT | VT_BYREF` value requires a nested `Variant`. EMPTY and NULL
cannot be BYREF targets.

```go
reference := opcda.Variant{Type: opcda.VTI4 | opcda.VTByRef, Value: int32(42)}
nested := opcda.Variant{
	Type:  opcda.VTVariant | opcda.VTByRef,
	Value: opcda.Variant{Type: opcda.VTR4, Value: float32(12.5)},
}
```

## Arrays

Use `opcda.Array` for a SAFEARRAY. `Bounds` lists dimensions in wire order,
with the rightmost (fastest-changing) dimension first. `Values` is flat in
that order. The example has three elements at indices −1, 0 and 1.

```go
history := opcda.Array{
	ElementType: opcda.VTR8,
	Bounds:      []opcda.ArrayBound{{Lower: -1, Count: 3}},
	Values:      []any{float64(1.5), float64(2.5), float64(3.5)},
}
v := opcda.Variant{Type: opcda.VTArray | history.ElementType, Value: history}
```

Use `v` in a [single or group write](usage.md#writing-values).

- The length of `Values` must equal the product of all dimension counts.
  Nil `Bounds` and nil `Values` together represent a null array. A dimension
  with count zero represents an empty array.
- Native arrays take plain Go payloads matching the declared element type.
  They support integers, floats, BOOL, BSTR, CY, DATE and ERROR.
- Use `ElementType: opcda.VTVariant` for mixed values, DECIMAL or nested
  arrays. Every element must be an `opcda.Variant`. A bare `int32` cannot
  distinguish `VT_I4` from `VT_INT` and is rejected before dispatch.
- Limits are 32 dimensions, 1,048,576 elements per array and 32 VARIANT
  levels including the outermost value. Each VARIANT array element and
  `VT_VARIANT | VT_BYREF` target adds a level. Typed elements and scalar
  BYREF pointers stay at the current level.

For example, these two elements have the same Go value and distinct OPC types.

```go
mixed := opcda.Array{
	ElementType: opcda.VTVariant,
	Bounds:      []opcda.ArrayBound{{Count: 2}},
	Values: []any{
		opcda.Variant{Type: opcda.VTI4, Value: int32(42)},
		opcda.Variant{Type: opcda.VTInt, Value: int32(42)},
	},
}
v := opcda.Variant{Type: opcda.VTArray | opcda.VTVariant, Value: mixed}
```

## Decoding failures

Known unsupported COM objects and records produce per-item errors so other
results and server HRESULTs remain available. Malformed or unknown encodings
can fail the whole RPC. BSTR and VARIANT array elements are decoded
independently even when a server reuses a nonzero pointer marker.
