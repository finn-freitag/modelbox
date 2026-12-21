//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// TestUsageErrorCodes: per-code error counts merge across flushes of the same
// hour and are summed per row and in the totals.
func TestUsageErrorCodes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	hour := time.Now().UTC().Truncate(time.Hour)
	base := store.UsageDelta{Hour: hour, APIKeyID: store.NilUUID, DeploymentID: "6f1d2a64-0c4f-4c1e-9a43-2f6f0f7b1a11",
		UserID: "0b6a0f1e-5d0c-4f1f-8d6e-9d1c2b3a4f55", Slug: "glm-ocr"}
	steps := []store.UsageDelta{base, base, base}
	steps[0].Requests, steps[0].Errors, steps[0].ErrorCodes = 3, 2, map[string]int64{"upstream_timeout": 1, "client_canceled": 1}
	steps[1].Requests, steps[1].Errors, steps[1].ErrorCodes = 2, 1, map[string]int64{"upstream_timeout": 1}
	steps[2].Requests = 5 // no errors: must not wipe the stored codes
	for i, d := range steps {
		if err := e.store.Q().AddUsage(ctx, []store.UsageDelta{d}); err != nil {
			t.Fatalf("flush %d: %v", i, err)
		}
	}
	rows, err := e.store.Q().QueryUsage(ctx, store.UsageFilter{From: hour.Add(-time.Hour), To: hour.Add(time.Hour), GroupBy: "hour"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	if r.Requests != 10 || r.Errors != 3 || r.ErrorCodes["upstream_timeout"] != 2 || r.ErrorCodes["client_canceled"] != 1 || len(r.ErrorCodes) != 2 {
		t.Fatalf("row = %+v", r)
	}

	admin := e.client()
	admin.login(adminEmail, adminPassword)
	st, body, _ := admin.do("GET", "/api/v1/usage?group_by=total&all=true&from="+hour.Add(-time.Hour).Format(time.RFC3339), nil)
	if st != 200 {
		t.Fatalf("usage %d %v", st, body)
	}
	codes, _ := body["totals"].(map[string]any)["error_codes"].(map[string]any)
	if codes["upstream_timeout"] != float64(2) || codes["client_canceled"] != float64(1) {
		t.Fatalf("totals = %v", body["totals"])
	}
}
