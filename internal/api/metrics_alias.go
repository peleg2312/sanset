package api

import "github.com/peleg2312/sanset/internal/metrics"

// VMClient and Series live in internal/metrics; the API keeps these names.
type (
	VMClient = metrics.VMClient
	Series   = metrics.Series
)
