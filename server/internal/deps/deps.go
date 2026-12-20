//go:build tools

// Package deps pins dependencies that later phases need but that nothing
// imports yet, so go.mod does not churn. Remove an import here once real code
// uses the module.
package deps

import (
	_ "github.com/pb33f/libopenapi-validator"
)
