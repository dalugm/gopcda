package main

import opcda "github.com/dalugm/gopcda"

func variantTypeName(vt opcda.VariantType) string {
	name := vt.String()
	base := vt &^ (opcda.VTArray | opcda.VTByRef)
	if base == opcda.VTEmpty && vt != opcda.VTEmpty {
		return name
	}
	if description := propertyTypeDescriptions[base]; description != "" {
		return name + " (" + description + ")"
	}
	return name
}

var propertyTypeDescriptions = map[opcda.VariantType]string{
	opcda.VTEmpty:    "empty",
	opcda.VTNull:     "null",
	opcda.VTI1:       "int8",
	opcda.VTI2:       "int16",
	opcda.VTI4:       "int32",
	opcda.VTI8:       "int64",
	opcda.VTUI1:      "uint8",
	opcda.VTUI2:      "uint16",
	opcda.VTUI4:      "uint32",
	opcda.VTUI8:      "uint64",
	opcda.VTInt:      "int32",
	opcda.VTUint:     "uint32",
	opcda.VTR4:       "float32",
	opcda.VTR8:       "float64",
	opcda.VTCY:       "currency",
	opcda.VTDate:     "date/time",
	opcda.VTBSTR:     "string",
	opcda.VTBool:     "bool",
	opcda.VTError:    "error code",
	opcda.VTDecimal:  "decimal",
	opcda.VTVariant:  "variant",
	opcda.VTDispatch: "IDispatch interface",
	opcda.VTUnknown:  "IUnknown interface",
	opcda.VTRecord:   "record",
}
