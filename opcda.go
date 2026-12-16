// Package opcda implements a high-level OPC DA (Data Access) client using
// go-opcda bindings and go-msrpc for cross-platform, pure-Go DCOM transport.
//
// Connect creates a server session. Reuse a Group for periodic batch reads and
// on-demand writes. The cmd tools are optional and are not used by the library.
package opcda

import (
	"errors"
	"strings"
	"unicode/utf8"
)

func validateItemID(id string) error {
	if id == "" || strings.ContainsRune(id, 0) || !utf8.ValidString(id) {
		return errors.New("opcda: ItemID must be nonempty valid UTF-8 without NUL")
	}
	return nil
}
