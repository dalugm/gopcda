package opcda

import (
	"context"

	"github.com/oiweiwei/go-msrpc/msrpc/dcom/oaut"
)

// connection is the internal transport used by Server and Group.
type connection interface {
	closeContext(ctx context.Context) error
	capabilities(ctx context.Context) (ServerCapabilities, error)
	writeItem(ctx context.Context, id string, value *oaut.Variant) (WriteStatus, error)
	readItem(ctx context.Context, id string) (*ReadResult, error)
	queryOrganization(ctx context.Context) (NamespaceOrganization, error)
	browseItemIDs(ctx context.Context, query browseQuery) ([]string, error)
	itemProperties(ctx context.Context, id string) ([]ItemProperty, error)
	addGroup(ctx context.Context, name string, updateRateMs int64, deadband float32) (*Group, error)
	addItems(ctx context.Context, groupID int, itemIDs []string) ([]*Item, error)
	removeItems(ctx context.Context, groupID int, itemIDs []string) (map[string]error, error)
	readGroup(ctx context.Context, groupID int, cache bool) ([]ReadResult, error)
	read(ctx context.Context, groupID int, itemIDs []string, cache bool) ([]ReadResult, error)
	write(
		ctx context.Context,
		groupID int,
		values map[string]any,
	) (map[string]ItemWriteResult, error)
	setGroupActive(
		ctx context.Context,
		groupID int,
		active bool,
	) error
	// removed means the local handle was retired, even if remote cleanup failed.
	removeGroup(ctx context.Context, groupID int) (removed bool, err error)
	getServerStatus(ctx context.Context) (*ServerStatus, error)
}
