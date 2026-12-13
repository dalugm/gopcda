package opcda

import (
	"context"
	"errors"
	"fmt"

	"github.com/oiweiwei/go-msrpc/ndr"
	props "github.com/oiweiwei/go-opcda/opc/opcda/iopcitemproperties/v0"
)

// Property discovery has no caller-supplied count to bound the response.
const maxItemProperties = 1000

type availablePropertiesResponse struct {
	props.QueryAvailablePropertiesResponse
}

func (r *availablePropertiesResponse) UnmarshalNDR(ctx context.Context, w ndr.Reader) error {
	*r = availablePropertiesResponse{}
	// Enumeration has no requested count. Cross-check all three arrays below.
	if err := r.QueryAvailablePropertiesResponse.UnmarshalNDR(
		ctx,
		bindingsReader{Reader: w, properties: true, count: -1},
	); err != nil {
		return err
	}
	if r.Return < 0 {
		return nil
	}
	n := int(r.Count)
	if n > maxItemProperties || len(r.PropertyIDs) != n || len(r.Descriptions) != n ||
		len(r.DataTypes) != n {
		return errors.New("inconsistent property metadata counts")
	}
	seen := make(map[uint32]bool, n)
	for _, id := range r.PropertyIDs {
		if seen[id] {
			return fmt.Errorf("duplicate property ID %d", id)
		}
		seen[id] = true
	}
	return nil
}

type propertyValuesResponse struct {
	props.GetItemPropertiesResponse
	count int
}

func (r *propertyValuesResponse) UnmarshalNDR(ctx context.Context, w ndr.Reader) error {
	r.GetItemPropertiesResponse = props.GetItemPropertiesResponse{}
	if err := r.GetItemPropertiesResponse.UnmarshalNDR(
		ctx,
		bindingsReader{Reader: w, properties: true, count: r.count},
	); err != nil {
		return err
	}
	if r.Return >= 0 && (len(r.Data) != r.count || len(r.Errors) != r.count) {
		return errors.New("inconsistent property value counts")
	}
	return nil
}
