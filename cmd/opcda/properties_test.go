package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"testing"

	opcda "github.com/dalugm/gopcda"
)

type propertyServer struct {
	fakeServer
	properties []opcda.ItemProperty
}

func TestPropertiesExplainCanonicalTypeAndQuality(t *testing.T) {
	propertyErr := &opcda.HRESULTError{
		Operation: "GetItemProperties property 100",
		Code:      0x80004005,
	}
	for _, tt := range []struct {
		name                          string
		id                            uint32
		value                         any
		err                           error
		canonical, class, description string
	}{
		{name: "canonical float", id: 1, value: int16(4), canonical: "VT_R4 (float32)"},
		{name: "array", id: 1, value: uint16(opcda.VTArray | opcda.VTR8), canonical: "VT_ARRAY | VT_R8 (float64)"},
		{name: "unknown canonical", id: 1, value: int16(-1), canonical: "VT_BYREF | VT_ARRAY | unknown(0x9FFF)"},
		{name: "good", id: 3, value: int16(192), class: "good", description: "Good"},
		{name: "vendor and limit bits", id: 3, value: int16(-61), class: "good", description: "Good"},
		{name: "uncertain", id: 3, value: uint16(0x44), class: "uncertain", description: "Uncertain (last usable value)"},
		{name: "reserved", id: 3, value: int16(0x80), class: "reserved", description: "Reserved quality"},
		{name: "ordinary value", id: 2, value: int16(192)},
		{name: "malformed canonical", id: 1, value: "4"},
		{name: "malformed quality", id: 3, value: int32(65536)},
		{name: "unavailable canonical", id: 1, value: int16(4), err: propertyErr},
		{name: "unavailable quality", id: 3, value: int16(192), err: propertyErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			err := printProperties(&out, "Pump.Value", []opcda.ItemProperty{
				{
					ID:       tt.id,
					DataType: opcda.VTI2,
					Variant:  opcda.Variant{Type: opcda.VTI2, Value: tt.value},
					Error:    tt.err,
				},
			})
			if !errors.Is(err, tt.err) {
				t.Fatalf("lost property error: %v", err)
			}
			var result struct{ Properties []propertyOutput }
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Properties) != 1 {
				t.Fatalf("lost property: %s", out.String())
			}
			row := result.Properties[0]
			if row.DataTypeName != "VT_I2 (int16)" || row.CanonicalTypeName != tt.canonical ||
				row.QualityClass != tt.class || row.QualityDescription != tt.description {
				t.Fatalf("incorrect property interpretation: %s", out.String())
			}
			wantValue := tt.value
			if tt.err != nil {
				wantValue = nil
			}
			wantJSON, _ := json.Marshal(wantValue)
			gotJSON, _ := json.Marshal(row.Value)
			if !bytes.Equal(wantJSON, gotJSON) {
				t.Fatalf("changed raw property value: %s", out.String())
			}
		})
	}
}

func TestPropertiesDistinguishAdvertisedAndReturnedTypes(t *testing.T) {
	var out bytes.Buffer
	err := printProperties(&out, "Pump.Value", []opcda.ItemProperty{
		{ID: 2, DataType: opcda.VTI4, Variant: opcda.Variant{Type: opcda.VTInt, Value: int32(7)}},
		{
			ID:       5,
			DataType: opcda.VTI4,
			Variant:  opcda.Variant{Type: opcda.VTByRef | opcda.VTI4, Value: int32(1)},
		},
		{ID: 100, DataType: opcda.VTBSTR, Variant: opcda.Variant{Type: opcda.VTNull}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Properties []propertyOutput }
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || len(got.Properties) != 3 {
		t.Fatalf("properties = %s, error = %v", out.String(), err)
	}
	a, b, c := got.Properties[0], got.Properties[1], got.Properties[2]
	if a.DataTypeName != "VT_I4 (int32)" || a.VariantType != "VT_INT" || string(a.Value) != "7" ||
		b.VariantType != "VT_BYREF | VT_I4" || string(b.Value) != "1" || len(b.AccessRights) != 1 || b.AccessRights[0] != "read" ||
		c.VariantType != "VT_NULL" || string(c.Value) != "null" {
		t.Fatalf("lost property type or payload: %s", out.String())
	}
}

func TestPropertiesDescribeTypesEvenWhenValuesAreUnavailable(t *testing.T) {
	types := []struct {
		code       opcda.VariantType
		wire, name string
	}{
		{opcda.VTEmpty, "0x0000", "VT_EMPTY (empty)"},
		{opcda.VTI4, "0x0003", "VT_I4 (int32)"},
		{opcda.VTBSTR, "0x0008", "VT_BSTR (string)"},
		{opcda.VTUnknown, "0x000D", "VT_UNKNOWN (IUnknown interface)"},
		{
			opcda.VTArray | opcda.VTByRef | opcda.VTR8,
			"0x6005",
			"VT_BYREF | VT_ARRAY | VT_R8 (float64)",
		},
		{0x0fff, "0x0FFF", "unknown(0x0FFF)"},
		{0x1003, "0x1003", "unknown(0x1003)"},
	}
	propertyErr := errors.New("property value unavailable")
	properties := make([]opcda.ItemProperty, len(types))
	for i, typ := range types {
		properties[i] = opcda.ItemProperty{
			ID:       uint32(200 + i),
			DataType: typ.code,
			Error:    propertyErr,
		}
	}
	var out bytes.Buffer
	if err := printProperties(&out, "Pump.Value", properties); !errors.Is(err, propertyErr) {
		t.Fatalf("lost property failure: %v", err)
	}
	var result struct {
		Properties []propertyOutput
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Properties) != len(types) {
		t.Fatalf("lost type metadata: %s", out.String())
	}
	for i, property := range result.Properties {
		if property.DataType != types[i].wire || property.DataTypeName != types[i].name ||
			property.VariantType != "" || string(property.Value) != "null" || property.Error != propertyErr.Error() {
			t.Fatalf("incorrect type metadata or lost failure: %+v", property)
		}
	}
}

func TestPropertiesCommandExplainsAccessRights(t *testing.T) {
	propertyErr := &opcda.HRESULTError{
		Operation: "GetItemProperties property 100",
		Code:      0x80004005,
	}
	for _, tt := range []struct {
		name     string
		value    any
		err      error
		want     []string
		wantJSON string
	}{
		{name: "read", value: int32(1), want: []string{"read"}, wantJSON: "1"},
		{name: "write", value: int32(2), want: []string{"write"}, wantJSON: "2"},
		{name: "read and write", value: int32(3), want: []string{"read", "write"}, wantJSON: "3"},
		{name: "no flags", value: int32(0), want: []string{}, wantJSON: "0"},
		{name: "unsigned", value: uint32(3), want: []string{"read", "write"}, wantJSON: "3"},
		{name: "unknown bit", value: int32(-2147483647), want: []string{"read", "unknown(0x80000000)"}, wantJSON: "-2147483647"},
		{name: "malformed", value: "3", wantJSON: `"3"`},
		{name: "failed", value: int32(3), err: propertyErr, wantJSON: "null"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &propertyServer{properties: []opcda.ItemProperty{
				{
					ID:       5,
					Name:     "Item Access Rights",
					DataType: opcda.VTI4,
					Variant:  opcda.Variant{Type: opcda.VTI4, Value: tt.value},
					Error:    tt.err,
				},
				{
					ID:       2,
					Name:     "Item Value",
					DataType: opcda.VTI4,
					Variant:  opcda.Variant{Type: opcda.VTI4, Value: int32(3)},
				},
			}}
			var out, diag bytes.Buffer
			err := run(t.Context(), []string{"properties", "Pump.Value"}, func(k string) string {
				return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
			}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return f, nil }, nil)
			if !errors.Is(err, tt.err) || !f.closed {
				t.Fatalf("error=%v closed=%v", err, f.closed)
			}
			var result struct {
				Properties []struct {
					Value        json.RawMessage
					AccessRights []string
					Error        string
				}
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if len(result.Properties) != 2 {
				t.Fatalf("lost properties: %s", out.String())
			}
			access := result.Properties[0]
			if !slices.Equal(access.AccessRights, tt.want) ||
				(access.AccessRights == nil) != (tt.want == nil) ||
				string(access.Value) != tt.wantJSON ||
				(access.Error != "") != (tt.err != nil) {
				t.Fatalf("incorrect rights or lost raw value: %s", out.String())
			}
			if result.Properties[1].AccessRights != nil {
				t.Fatalf("interpreted an ordinary value as access rights: %s", out.String())
			}
		})
	}
}

func TestPropertiesKeepDescriptionWhenAnotherValueCannotBeJSONEncoded(t *testing.T) {
	var out bytes.Buffer
	err := printProperties(&out, "Pump.Value", []opcda.ItemProperty{
		{
			ID:       101,
			Name:     "Item Description",
			DataType: 8,
			Variant:  opcda.Variant{Type: opcda.VTBSTR, Value: "Pump speed"},
		},
		{
			ID:       2,
			Name:     "Value",
			DataType: 5,
			Variant:  opcda.Variant{Type: opcda.VTR8, Value: math.NaN()},
		},
	})
	var got struct {
		DescriptionStatus string
		Properties        []struct {
			Value any
			Error string
		}
	}
	if err == nil {
		t.Fatal("expected a non-JSON value error")
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.DescriptionStatus != "available" || len(got.Properties) != 2 ||
		got.Properties[0].Value != "Pump speed" ||
		got.Properties[1].Error == "" {
		t.Fatalf("output=%s", out.String())
	}
}

func (f *fakeServer) ItemProperties(context.Context, string) ([]opcda.ItemProperty, error) {
	return nil, f.err
}

func (f *propertyServer) ItemProperties(
	_ context.Context,
	id string,
) ([]opcda.ItemProperty, error) {
	f.id = id
	return f.properties, f.err
}

func TestPropertiesCommandReportsDescriptionStates(t *testing.T) {
	for _, tt := range []struct {
		name, status string
		properties   []opcda.ItemProperty
		failed       bool
	}{
		{"missing", "notProvided", nil, false},
		{"empty", "empty", []opcda.ItemProperty{{ID: 101, Name: "Item Description", DataType: 8, Variant: opcda.Variant{Type: opcda.VTBSTR, Value: ""}}}, false},
		{"available", "available", []opcda.ItemProperty{{ID: 101, Name: "Item Description", DataType: 8, Variant: opcda.Variant{Type: opcda.VTBSTR, Value: "\u6d41\u91cf"}}}, false},
		{"failure", "error", []opcda.ItemProperty{{ID: 101, Name: "Item Description", DataType: 8, Error: errors.New("access denied")}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &propertyServer{properties: tt.properties}
			var out, diag bytes.Buffer
			err := run(
				t.Context(),
				[]string{"properties", "Pump.Value"},
				func(k string) string { return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k] },
				&out,
				&diag,
				func(context.Context, opcda.ServerConfig) (server, error) { return f, nil },
				nil,
			)
			if (err != nil) != tt.failed || !f.closed || f.id != "Pump.Value" {
				t.Fatalf("err=%v server=%+v", err, f)
			}
			var got struct {
				ItemID            string
				DescriptionStatus string
				Properties        []struct {
					ID    uint32
					Value any
					Error string
				}
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.ItemID != "Pump.Value" || got.DescriptionStatus != tt.status ||
				len(got.Properties) != len(tt.properties) {
				t.Fatalf("output=%s", out.String())
			}
			if tt.failed && got.Properties[0].Error == "" {
				t.Fatalf("missing error: %s", out.String())
			}
			if tt.name == "available" && got.Properties[0].Value != "\u6d41\u91cf" {
				t.Fatalf("lost description: %s", out.String())
			}
		})
	}
}

func TestPropertiesCommandConnects(t *testing.T) {
	want := errors.New("connection unavailable")
	var out, diag bytes.Buffer
	err := run(t.Context(), []string{"properties", "Pump.Value"}, func(k string) string {
		return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
	}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return nil, want }, nil)
	if !errors.Is(err, want) {
		t.Fatalf("properties did not reach connection: %v", err)
	}
}

func TestPropertiesCommandKeepsResultsOnCleanupFailure(t *testing.T) {
	cleanupErr := errors.New("release interface failed")
	propertyErr := &opcda.HRESULTError{
		Operation: "GetItemProperties property 100",
		Code:      0x80004005,
	}
	for _, tt := range []struct {
		name       string
		properties []opcda.ItemProperty
	}{
		{name: "read failed"},
		{name: "empty result", properties: []opcda.ItemProperty{}},
		{name: "partial property failure", properties: []opcda.ItemProperty{
			{ID: 101, Name: "Item Description", DataType: opcda.VTBSTR, Variant: opcda.Variant{Type: opcda.VTBSTR, Value: "Pump speed"}},
			{ID: 100, Name: "EU Units", DataType: opcda.VTBSTR, Error: propertyErr},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &propertyServer{fakeServer: fakeServer{err: cleanupErr}, properties: tt.properties}
			var out, diag bytes.Buffer
			err := run(t.Context(), []string{"properties", "Pump.Value"}, func(k string) string {
				return map[string]string{"OPCDA_HOST": "host", "OPCDA_CLSID": "clsid"}[k]
			}, &out, &diag, func(context.Context, opcda.ServerConfig) (server, error) { return f, nil }, nil)
			if !errors.Is(err, cleanupErr) || !f.closed {
				t.Fatalf("error=%v closed=%v", err, f.closed)
			}
			if tt.properties == nil {
				if out.Len() != 0 {
					t.Fatalf("printed failed query: %s", out.String())
				}
				return
			}
			var result struct {
				ItemID            string
				DescriptionStatus string
				Properties        []propertyOutput
			}
			if decodeErr := json.Unmarshal(out.Bytes(), &result); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			if result.ItemID != "Pump.Value" || len(result.Properties) != len(tt.properties) {
				t.Fatalf("lost properties: %+v", result)
			}
			if len(tt.properties) == 0 {
				if result.DescriptionStatus != "notProvided" {
					t.Fatalf("lost empty query: %+v", result)
				}
			} else if result.DescriptionStatus != "available" || string(result.Properties[0].Value) != `"Pump speed"` ||
				result.Properties[1].HRESULT != "0x80004005" || result.Properties[1].Operation != propertyErr.Operation ||
				result.Properties[1].Error == "" || !errors.Is(err, propertyErr) {
				t.Fatalf("lost property value or error: %+v, %v", result, err)
			}
		})
	}
}
