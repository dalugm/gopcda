package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	opcda "github.com/dalugm/gopcda"
)

const (
	propertyCanonicalType uint32 = 1
	propertyQuality       uint32 = 3
	propertyAccessRights  uint32 = 5
)

type propertyOutput struct {
	ID                 uint32          `json:"id"`
	Name               string          `json:"name"`
	DataType           string          `json:"dataType"`
	DataTypeName       string          `json:"dataTypeName"`
	VariantType        string          `json:"variantType,omitempty"`
	Value              json.RawMessage `json:"value"`
	CanonicalTypeName  string          `json:"canonicalTypeName,omitempty"`
	QualityClass       string          `json:"qualityClass,omitempty"`
	QualityDescription string          `json:"qualityDescription,omitempty"`
	AccessRights       []string        `json:"accessRights,omitzero"`
	errorOutput
}

func runProperties(ctx context.Context, srv server, id string, out io.Writer) error {
	properties, err := srv.ItemProperties(ctx, id)
	if err != nil && properties == nil {
		return err
	}
	return errors.Join(err, printProperties(out, id, properties))
}

func printProperties(out io.Writer, id string, properties []opcda.ItemProperty) error {
	result := struct {
		ItemID            string           `json:"itemId"`
		DescriptionStatus string           `json:"descriptionStatus"`
		Properties        []propertyOutput `json:"properties"`
	}{ItemID: id, DescriptionStatus: "notProvided", Properties: make([]propertyOutput, 0, len(properties))}
	var failures []error
	for _, p := range properties {
		row := propertyOutput{
			ID:           p.ID,
			Name:         p.Name,
			DataType:     fmt.Sprintf("0x%04X", uint16(p.DataType)),
			DataTypeName: variantTypeName(p.DataType),
		}
		var encodeErr error
		if p.Error != nil {
			row.errorOutput = describeError(p.Error)
			failures = append(failures, p.Error)
		} else {
			row.VariantType = p.Variant.Type.String()
			row.Value, encodeErr = json.Marshal(p.Variant.Value)
			if encodeErr != nil {
				// A non-finite value must not hide successfully read metadata.
				encodeErr = fmt.Errorf("property %d: encode value: %w", p.ID, encodeErr)
				row.Error = encodeErr.Error()
				failures = append(failures, encodeErr)
			}
		}
		if row.Error == "" {
			switch p.ID {
			case propertyCanonicalType:
				if code, ok := propertyWord(p.Variant.Value); ok {
					row.CanonicalTypeName = variantTypeName(opcda.VariantType(code))
				}
			case propertyQuality:
				if code, ok := propertyWord(p.Variant.Value); ok {
					quality := opcda.Quality(code)
					row.QualityClass = qualityClass(quality)
					row.QualityDescription = quality.Description()
				}
			case propertyAccessRights:
				row.AccessRights = accessRightsNames(p.Variant.Value)
			}
		}
		if p.ID == opcda.PropertyItemDescription {
			switch value, ok := p.Variant.Value.(string); {
			case p.Error != nil:
				result.DescriptionStatus = "error"
			case !ok:
				result.DescriptionStatus = "error"
				row.Error = "item description is not a string"
				failures = append(failures, errors.New(row.Error))
			case value == "":
				result.DescriptionStatus = "empty"
			default:
				result.DescriptionStatus = "available"
			}
		}
		result.Properties = append(result.Properties, row)
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return errors.Join(encoder.Encode(result), errors.Join(failures...))
}

// These standard properties contain a 16-bit code, even when carried in VT_I2.
func propertyWord(value any) (uint16, bool) {
	switch value := value.(type) {
	case int16:
		return uint16(value), true
	case uint16:
		return value, true
	default:
		return 0, false
	}
}

func accessRightsNames(value any) []string {
	var rights opcda.AccessRights
	switch value := value.(type) {
	case int32:
		// VT_I4 is signed, but access rights are a 32-bit mask. Preserve high bits.
		rights = opcda.AccessRights(value)
	case uint32:
		rights = opcda.AccessRights(value)
	default:
		// Do not infer permissions from a malformed or unavailable property.
		return nil
	}
	names := []string{}
	if rights.CanRead() {
		names = append(names, "read")
	}
	if rights.CanWrite() {
		names = append(names, "write")
	}
	if unknown := rights &^ (opcda.AccessRead | opcda.AccessWrite); unknown != 0 {
		names = append(names, fmt.Sprintf("unknown(0x%08X)", unknown))
	}
	return names
}
