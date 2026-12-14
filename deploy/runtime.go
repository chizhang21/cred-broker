// Package deploy keeps the manual and Helm database grants in sync.
package deploy

import _ "embed"

//go:embed postgres-runtime.sql
var RuntimeGrants string
