// Command catalog-gen builds templates/catalog.json from templates/*.yaml.
//
//	catalog-gen [-dir templates] [-out templates/catalog.json] [-check]
//
// Every template is strictly validated (see internal/catalog). The output is
// deterministic: templates sorted by id, sorted keys, and generated_at is
// kept from the existing file when the content did not change. With -check
// nothing is written and the exit status is 1 if any template is invalid or
// the output file is stale (CI).
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/finn-freitag/modelbox/internal/catalog"
	"github.com/finn-freitag/modelbox/internal/fsutil"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, time.Now); err != nil {
		fmt.Fprintln(os.Stderr, "catalog-gen:", err)
		os.Exit(1)
	}
}

// errStale is returned in -check mode when the output is out of date.
var errStale = errors.New("catalog is stale: run `make catalog` and commit the result")

func run(args []string, stdout io.Writer, now func() time.Time) error {
	fsFlags := flag.NewFlagSet("catalog-gen", flag.ContinueOnError)
	dir := fsFlags.String("dir", "templates", "directory containing <id>.yaml templates")
	out := fsFlags.String("out", "templates/catalog.json", "catalog.json output path")
	check := fsFlags.Bool("check", false, "only verify that the output is up to date and valid")
	if err := fsFlags.Parse(args); err != nil {
		return err
	}
	if fsFlags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", fsFlags.Args())
	}

	templates, err := catalog.LoadDir(*dir)
	if err != nil {
		return err
	}

	existing, err := os.ReadFile(*out)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	generatedAt := now().UTC().Truncate(time.Second)
	candidate, err := catalog.New(templates, generatedAt)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		if prev, err := catalog.Parse(existing); err == nil && prev.SameContent(candidate) {
			candidate.GeneratedAt = prev.GeneratedAt
		}
	}
	data, err := candidate.Marshal()
	if err != nil {
		return err
	}

	if *check {
		if !bytes.Equal(existing, data) {
			return errStale
		}
		fmt.Fprintf(stdout, "%s is up to date (%d templates)\n", *out, len(candidate.Templates))
		return nil
	}
	if bytes.Equal(existing, data) {
		fmt.Fprintf(stdout, "%s unchanged (%d templates)\n", *out, len(candidate.Templates))
		return nil
	}
	if err := fsutil.WriteFileAtomic(*out, data, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %s (%d templates)\n", *out, len(candidate.Templates))
	return nil
}
