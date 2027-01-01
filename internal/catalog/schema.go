package catalog

import (
	"slices"

	"github.com/finn-freitag/modelbox/internal/catalog/options"
)

// imageKinds maps the image capabilities to the option endpoint kinds.
var imageKinds = map[Capability]string{
	CapImageGen: options.ApplyImageGen, CapImageEdit: options.ApplyImageEdit, CapImageUpscale: options.ApplyUpscale,
	CapImageCutout: options.ApplyCutout, CapImageLayers: options.ApplyLayers,
}

// TrimSchema removes the options that none of the capabilities uses from an
// options schema. Image models do very different things with one driver; the
// other drivers' options are left as they are.
func TrimSchema(driver string, caps []Capability, schema map[string]any) {
	if driver != DriverSDCPP && driver != DriverRembg {
		return
	}
	props, _ := schema["properties"].(map[string]any)
	for name := range props {
		s, ok := options.Lookup(driver, name)
		if ok && !slices.ContainsFunc(caps, func(c Capability) bool { return slices.Contains(s.Applies, imageKinds[c]) }) {
			delete(props, name)
		}
	}
}
