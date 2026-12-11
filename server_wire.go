package opcda

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/oiweiwei/go-msrpc/msrpc/dtyp"
	iopcserver "github.com/oiweiwei/go-opcda/opc/opcda/iopcserver/v0"
)

func temporaryGroupRequest() *iopcserver.AddGroupRequest {
	return &iopcserver.AddGroupRequest{
		This:                orpcThis(),
		RequestedUpdateRate: 1000,
		ClientGroup:         1,
		RIID:                iopcItemMgtIID,
		NullMask:            iopcserver.AddGroupNullMaskRequestAll,
	}
}

func persistentGroupRequest(
	name string,
	rate uint32,
	deadband float32,
) *iopcserver.AddGroupRequest {
	return &iopcserver.AddGroupRequest{
		This:                orpcThis(),
		Name:                name,
		Active:              true,
		RequestedUpdateRate: rate,
		RIID:                iopcItemMgtIID,
		PercentDeadband:     deadband,
		// The caller specifies a deadband even when its value is zero.
		NullMask: iopcserver.AddGroupNullMaskTimeBias,
	}
}

// FILETIME counts 100 ns ticks from 1601-01-01 UTC. Split seconds first so
// the conversion also works outside the range of a signed nanosecond count.
func filetimeUTC(ft dtyp.Filetime) time.Time {
	const ticksPerSecond = 10_000_000
	const unixEpochSeconds = 11_644_473_600
	ticks := uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
	seconds := int64(ticks/ticksPerSecond) - unixEpochSeconds
	nanos := int64(ticks%ticksPerSecond) * 100
	return time.Unix(seconds, nanos).UTC()
}

func serverStatusFromResponse(r *iopcserver.GetStatusResponse) (*ServerStatus, error) {
	if r.Return < 0 {
		return nil, hresultError("GetStatus", "", r.Return)
	}
	s := r.ServerStatus
	if s == nil {
		return nil, errors.New("GetStatus: successful response contains null status")
	}
	if s.StartTime == nil || s.CurrentTime == nil || s.LastUpdateTime == nil {
		return nil, errors.New("GetStatus: missing server timestamp")
	}
	return &ServerStatus{
		StartTime:      filetimeUTC(*s.StartTime),
		CurrentTime:    filetimeUTC(*s.CurrentTime),
		LastUpdateTime: filetimeUTC(*s.LastUpdateTime),
		VendorInfo:     s.VendorInformation,
		ProductVersion: fmt.Sprintf("%d.%d.%d", s.MajorVersion, s.MinorVersion, s.BuildNumber),
		State:          int(s.ServerState),
	}, nil
}

func (c *dcomConn) getServerStatus(ctx context.Context) (*ServerStatus, error) {
	if err := c.beginObjectOperation(); err != nil {
		return nil, err
	}
	defer c.groupOps.Done()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	req := &iopcserver.GetStatusRequest{This: orpcThis()}
	resp := &iopcserver.GetStatusResponse{}
	if err := c.invokeServer(ctx, req, resp); err != nil {
		return nil, fmt.Errorf("GetStatus (opnum %d): %w", req.OpNum(), err)
	}
	return serverStatusFromResponse(resp)
}
