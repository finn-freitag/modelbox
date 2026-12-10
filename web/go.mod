// This file only marks web/ as a separate (empty) Go module so that
// "go test ./..." / "go vet ./..." in the repository root do not descend into
// web/node_modules (some npm packages ship Go sources).
module github.com/finn-freitag/modelbox/web

go 1.27
