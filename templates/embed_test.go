package templates

import "testing"

func TestEmbeddedCatalog(t *testing.T) {
	c, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Templates) == 0 {
		t.Fatal("embedded catalog is empty")
	}
}
