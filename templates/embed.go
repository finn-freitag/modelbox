// Package templates embeds the generated model catalog (catalog.json),
// the trusted baseline catalog compiled into the dashboard. Regenerate it
// with `make catalog` after editing the YAML templates in this directory.
package templates

import (
	_ "embed"

	"github.com/finn-freitag/modelbox/internal/catalog"
)

// CatalogJSON is the raw embedded catalog.json.
//
//go:embed catalog.json
var CatalogJSON []byte

// Catalog parses and validates the embedded catalog.
func Catalog() (*catalog.Catalog, error) { return catalog.Parse(CatalogJSON) }
