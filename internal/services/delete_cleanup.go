package services

import "github.com/fastgateway-dev/backend-v2/internal/cleanup"

// ErrClusterCleanup is cleanup.ErrClusterCleanup, re-exported so handlers can
// match it next to the other service errors. See that package for the
// contract: a delete whose cluster cleanup failed keeps its row for a retry.
var ErrClusterCleanup = cleanup.ErrClusterCleanup
