package commands

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"

	"github.com/datatug/datatug-cli/pkg/dbcopy"
)

// errLegacySQLRetired is returned unconditionally by updateUrlConfig now that
// the unguarded legacy SQL execution path has been retired.
var errLegacySQLRetired = errors.New("updateUrlConfig has been retired because unguarded legacy SQL execution is outside unified access grants; use `datatug query run` instead")

// Retirement of remote db copy compatibility cannot start before the release
// carrying this notice is published.
const remoteCopyCompatibilityNotice = "Compatibility notice: remote db copy targets use reachable write credentials without an access grant or deadline (accident prevention only). After at least two weeks of published warning, a future release will require --confirm-write-target=<database> and refuse Space-recorded targets. That flag is not available in this release; local files and loopback targets remain unchanged."

// This is a notice classifier, never an authorization or endpoint validator.
// Ambiguous non-file destinations get the notice; no target is refused here.
func warnRemoteCopyTarget(w io.Writer, target dbcopy.BackendRef) {
	switch target.Scheme {
	case "sqlite", "duckdb", "ingitdb", "http", "https":
		return // These source forms name files or a local project descriptor.
	}
	u, _ := url.Parse(target.Path)
	host := ""
	if u != nil {
		host = u.Hostname()
	}
	for _, address := range []string{target.CouchDBHost, target.PostgRESTHost, target.ClickHouseAddress, target.LibSQLHost, target.TypesenseHost} {
		if address != "" {
			host = (&url.URL{Host: address}).Hostname()
		}
	}
	if strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback() {
		return
	}
	_, _ = fmt.Fprintln(w, remoteCopyCompatibilityNotice)
}
