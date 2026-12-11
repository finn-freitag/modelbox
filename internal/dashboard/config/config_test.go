package config

import "testing"

func TestAdminPasswordMustChange(t *testing.T) {
	load := func(v string) (*Config, error) {
		return Load(func(k string) string {
			switch k {
			case "MODELBOX_DATABASE_URL":
				return "postgres://x"
			case "MODELBOX_ADMIN_PASSWORD_MUST_CHANGE":
				return v
			}
			return ""
		})
	}
	if c, err := load(""); err != nil || !c.AdminPasswordMustChange {
		t.Fatalf("default: %v %v", c.AdminPasswordMustChange, err)
	}
	if c, err := load("false"); err != nil || c.AdminPasswordMustChange {
		t.Fatalf("false: %v %v", c.AdminPasswordMustChange, err)
	}
	if _, err := load("maybe"); err == nil {
		t.Fatal("invalid value accepted")
	}
	if c, _ := load(""); c.MaxInferenceBodyBytes != 16<<20 {
		t.Fatalf("inference body default %d", c.MaxInferenceBodyBytes)
	}
}
