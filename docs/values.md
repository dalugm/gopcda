# OPC DA value types

[README](../README.md) · [Go guide](usage.md) · [CLI write types](cli.md#write)

Use `Item.CanonicalType` to inspect the type advertised at registration.
`ReadResult.Value` holds the actual Go value returned by a read.
`ItemProperty.DataType` describes the property itself. For example, property 1
can be a 16-bit integer with value `4`, identifying a `VT_R4` point.

## Type mapping

For group writes, set `WriteRequest.Variant` to an explicit `Variant` with
the corresponding VARTYPE and payload. In the table, Go types
such as `Currency` and constants such as `VTR8` belong to `opcda`. Use the
named constants from [vartype.go](../vartype.go) in application code.

| Automation type | Code | Go read value | Go write input |
| --- | --- | --- | --- |
| `VT_EMPTY` | `0x0000` | `nil` | `Variant{Type: VTEmpty}` |
| `VT_NULL` | `0x0001` | `nil` | `Variant{Type: VTNull}` |
| `VT_I1` / `VT_UI1` | `0x0010` / `0x0011` | `int8` / `uint8` | Same |
| `VT_I2` / `VT_UI2` | `0x0002` / `0x0012` | `int16` / `uint16` | Same |
| `VT_I4` / `VT_UI4` | `0x0003` / `0x0013` | `int32` / `uint32` | Same |
| `VT_I8` / `VT_UI8` | `0x0014` / `0x0015` | `int64` / `uint64` | Same |
| `VT_INT` / `VT_UINT` | `0x0016` / `0x0017` | `int32` / `uint32` | Explicit `Variant` with `VTInt` or `VTUint` |
| `VT_R4` / `VT_R8` | `0x0004` / `0x0005` | `float32` / `float64` | Finite values of the same type |
| `VT_CY` | `0x0006` | `Currency` | Same |
| `VT_DATE` | `0x0007` | `time.Time` | Same |
| `VT_BSTR` | `0x0008` | `string` | Valid UTF-8 string |
| `VT_ERROR` | `0x000A` | `ErrorCode` | Same |
| `VT_BOOL` | `0x000B` | `bool` | Same |
| `VT_DECIMAL` | `0x000E` | `Decimal` | Same |
| `VT_ARRAY` flag | `0x2000` | `Array` | Same |
| `VT_BYREF` flag | `0x4000` | `Variant` | Same |
| `VT_VARIANT` | `0x000C` | `Variant` inside an array or BYREF wrapper | Same contexts only |
| `VT_DISPATCH` / `VT_UNKNOWN` / `VT_RECORD` | `0x0009` / `0x000D` / `0x0024` | Unsupported value error | Unsupported |

## Choosing a write type

The Go type determines the outgoing VARTYPE. Convert Go `int` and `uint`
to an explicit width. For example, `int32(42)` requests `VT_I4`. To request
`VT_INT` instead, use `opcda.Variant{Type: opcda.VTInt, Value: int32(42)}`.
Use `uint32` with `VTUint`. Raw pointers, slices and untyped `nil` are
unsupported. The server decides which conversions it accepts.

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
amount := opcda.Decimal{Lo: 12345, Scale: 2} // 123.45
price := opcda.Currency(1234500)           // 123.4500
```

## Variants and references

Ordinary `VT_EMPTY` and `VT_NULL` reads both produce `nil`. Inside VARIANT
arrays and BYREF values, `Variant.Type` preserves the original tag. A BYREF
read gives a snapshot. Modifying it has no effect on the server.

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
```

For [group writes](usage.md#writing-values), wrap this array in a `Variant`
with type `opcda.VTArray | opcda.VTR8`.

- The length of `Values` must equal the product of all dimension counts.
  Nil `Bounds` and nil `Values` together represent a null array. A dimension
  with count zero represents an empty array.
- Native arrays support integers, floats, BOOL, BSTR, CY, DATE and ERROR.
  Use `ElementType: opcda.VTVariant` for mixed values, DECIMAL or nested
  arrays. Preserve type tags with `opcda.Variant` elements.
- Limits are 32 dimensions, 1,048,576 elements per array and 32 VARIANT
  levels including the outermost value. Each VARIANT array element and
  `VT_VARIANT | VT_BYREF` target adds a level. Typed elements and scalar
  BYREF pointers stay at the current level.

## Decoding failures

Known unsupported COM objects and records produce per-item errors so other
results and server HRESULTs remain available. Malformed or unknown encodings
can fail the whole RPC. BSTR and VARIANT array elements are decoded
independently even when a server reuses a nonzero pointer marker.
