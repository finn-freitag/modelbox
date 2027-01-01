package sdcpp

import (
	"embed"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/drivers"
	"github.com/finn-freitag/modelbox/internal/imageapi"
	modelboxv1 "github.com/finn-freitag/modelbox/internal/proto/modelbox/v1"
)

//go:embed scripts/*.dgl
var scriptFS embed.FS

// upscaler is a recipe of this driver: a script for sd-server's script engine
// and the files it loads.
type upscaler struct {
	roles  []string
	scales []int64
}

// scripts are the recipes implemented by scripts/<name>.dgl.
var scripts = map[string]upscaler{
	catalog.RecipeUpscaleESRGAN:    {roles: []string{"upscaler"}, scales: []int64{2, 4}},
	catalog.RecipeUpscaleKandinsky: {roles: []string{"diffusion_model", "vae"}, scales: []int64{1, 2, 4}},
}

// scriptJob is a request to run a script.
type scriptJob struct {
	Source string                 `json:"source"`
	Inputs map[string]scriptInput `json:"inputs"`
}

type scriptInput struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

// script translates an upscale request. Scripts can read and write files, so
// nothing but checked numbers, fixed words and validated file names gets into
// the source; the image is passed as data.
func (d *Driver) script(set *modelboxv1.FileSet, r *imageapi.Request) (*scriptJob, error) {
	if len(r.Images) != 1 || r.Mask != "" || r.Prompt != "" {
		return nil, errors.New("upscaling takes exactly one image and nothing else")
	}
	u, o := scripts[set.GetRecipe()], r.Options
	num := func(p *int64, def, lo, hi int64) int64 {
		if p == nil {
			return def
		}
		return min(max(*p, lo), hi)
	}
	scale := num(o.Scale, 2, math.MinInt64, math.MaxInt64)
	ok := false
	for _, s := range u.scales {
		ok = ok || s == scale
	}
	if !ok {
		return nil, fmt.Errorf("this model cannot enlarge by %d (possible: %s)", scale, strings.Trim(strings.Join(strings.Fields(fmt.Sprint(u.scales)), ", "), "[]"))
	}
	format := "png"
	if o.OutputFormat != nil {
		if format = *o.OutputFormat; format != "png" && format != "jpeg" && format != "webp" {
			return nil, errors.New("unknown output format")
		}
	}
	src, err := scriptFS.ReadFile("scripts/" + set.GetRecipe() + ".dgl")
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("# version: 0.0.0\n\nvar {\n")
	for _, f := range set.GetFiles() { // names checked by fileSet, serverDir by NewWithConfig
		fmt.Fprintf(&b, "    %s_path = \"%s/%s\"\n", f.GetRole(), d.serverDir, drivers.SDCPPFile(f))
	}
	for _, v := range []struct {
		name string
		val  int64
	}{{"scale", scale}, {"creativity", num(o.Creativity, 2, 0, 8)}, {"seed", num(o.Seed, 42, 0, math.MaxUint32)}, {"quality", num(o.OutputCompression, 90, 1, 100)}} {
		b.WriteString("    " + v.name + " = " + strconv.FormatInt(v.val, 10) + "\n")
	}
	b.WriteString("    format = \"" + format + "\"\n}\n\n")
	b.Write(src)
	return &scriptJob{Source: b.String(), Inputs: map[string]scriptInput{"image": {Type: "bytes", Value: r.Images[0]}}}, nil
}
