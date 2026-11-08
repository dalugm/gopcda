package main

import (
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
	ID                 uint32   `json:"id"`
	Name               string   `json:"name"`
	DataType           string   `json:"dataType"`
	DataTypeName       string   `json:"dataTypeName"`
	Value              any      `json:"value"`
	CanonicalTypeName  string   `json:"canonicalTypeName,omitempty"`
	QualityClass       string   `json:"qualityClass,omitempty"`
	QualityDescription string   `json:"qualityDescription,omitempty"`
	AccessRights       []string `json:"accessRights,omitzero"`
	Error              string   `json:"error,omitempty"`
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
			DataType:     fmt.Sprintf("0x%04X", p.DataType),
			DataTypeName: variantTypeName(p.DataType),
			Value:        p.Value,
		}
		if p.Error != nil {
			row.Value = nil
			row.Error = p.Error.Error()
			failures = append(failures, p.Error)
		} else if _, err := json.Marshal(row.Value); err != nil {
			// A non-finite value must not hide successfully read metadata.
			err = fmt.Errorf("property %d: encode value: %w", p.ID, err)
			row.Value = nil
			row.Error = err.Error()
			failures = append(failures, err)
		}
		if row.Error == "" {
			switch p.ID {
			case propertyCanonicalType:
				if code, ok := propertyWord(p.Value); ok {
					row.CanonicalTypeName = variantTypeName(code)
				}
			case propertyQuality:
				if code, ok := propertyWord(p.Value); ok {
					row.QualityClass = qualityClass(int16(code))
					row.QualityDescription = opcda.QualityDescription(int16(code))
				}
			case propertyAccessRights:
				row.AccessRights = accessRightsNames(p.Value)
			}
		}
		if p.ID == opcda.PropertyItemDescription {
			switch value, ok := p.Value.(string); {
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
	if err := encoder.Encode(result); err != nil {
		return err
	}
	return errors.Join(failures...)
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
	var rights uint32
	switch value := value.(type) {
	case int32:
		// VT_I4 is signed, but access rights are a 32-bit mask. Preserve high bits.
		rights = uint32(value)
	case uint32:
		rights = value
	default:
		// Do not infer permissions from a malformed or unavailable property.
		return nil
	}
	names := []string{}
	if rights&opcda.AccessRead != 0 {
		names = append(names, "read")
	}
	if rights&opcda.AccessWrite != 0 {
		names = append(names, "write")
	}
	if unknown := rights &^ (opcda.AccessRead | opcda.AccessWrite); unknown != 0 {
		names = append(names, fmt.Sprintf("unknown(0x%08X)", unknown))
	}
	return names
}
