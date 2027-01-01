package options

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func p(v float64) *float64 { return &v }

func TestSpecsWellFormed(t *testing.T) {
	for _, d := range Drivers() {
		for _, s := range Specs(d) {
			if s.Description == "" || s.Placement == "" || len(s.Applies) == 0 {
				t.Errorf("%s.%s: incomplete spec", d, s.Name)
			}
			if s.Default != nil {
				if _, err := Normalize(d, Values{s.Name: s.Default}); err != nil {
					t.Errorf("%s.%s: default invalid: %v", d, s.Name, err)
				}
			}
			if (s.Type == TypeEnum || s.Type == TypeBoolOrEnum) && len(s.Enum) == 0 {
				t.Errorf("%s.%s: enum without values", d, s.Name)
			}
		}
	}
	if !reflect.DeepEqual(Drivers(), []string{DriverOllama, DriverRembg, DriverSDCPP, DriverWhisperCPP}) {
		t.Errorf("Drivers() = %v", Drivers())
	}
	if _, ok := Lookup(DriverOllama, "num_ctx"); !ok {
		t.Error("num_ctx missing")
	}
}

func TestNormalize(t *testing.T) {
	got, err := Normalize(DriverOllama, Values{
		"num_ctx":     8192.0, // JSON number
		"temperature": 1,      // YAML int for a float option
		"stop":        "\n\n",
		"keep_alive":  "30m",
		"think":       "high",
		"format":      map[string]any{"type": "object"},
		"use_mmap":    false,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Values{
		"num_ctx":     int64(8192),
		"temperature": 1.0,
		"stop":        []string{"\n\n"},
		"keep_alive":  "30m",
		"think":       "high",
		"format":      map[string]any{"type": "object"},
		"use_mmap":    false,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}

	bad := []Values{
		{"nope": 1},
		{"num_ctx": 8192.5},
		{"num_ctx": "8192"},
		{"num_ctx": 64}, // below schema minimum
		{"temperature": 9.0},
		{"temperature": "hot"},
		{"use_mmap": "yes"},
		{"stop": []any{"a", 1}},
		{"stop": []any{""}},
		{"keep_alive": "forever"},
		{"keep_alive": 1.5},
		{"think": "extreme"},
		{"top_p": nil},
	}
	for _, v := range bad {
		if _, err := Normalize(DriverOllama, v); err == nil {
			t.Errorf("Normalize(%v) succeeded", v)
		}
	}
	var oe *Error
	_, err = Normalize(DriverOllama, Values{"bogus": 1})
	if !errors.As(err, &oe) || oe.Option != "bogus" || len(oe.Allowed) == 0 || !strings.Contains(err.Error(), "num_ctx") {
		t.Fatalf("unknown option error = %v", err)
	}
	if _, err := Normalize("vllm", nil); err == nil {
		t.Error("unknown driver accepted")
	}
}

func TestNormalizeWhisper(t *testing.T) {
	if _, err := Normalize(DriverWhisperCPP, Values{"language": "de", "response_format": "srt", "beam_size": 5}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []Values{
		{"language": "../../etc"},
		{"language": "German"},
		{"response_format": "xml"},
		{"prompt": strings.Repeat("x", 5000)},
		{"num_ctx": 2048}, // ollama option
	} {
		if _, err := Normalize(DriverWhisperCPP, v); err == nil {
			t.Errorf("Normalize(%v) succeeded", v)
		}
	}
}

func TestParseStringsAndFormat(t *testing.T) {
	got, err := ParseStrings(DriverWhisperCPP, map[string]string{
		"temperature": "0.2", "translate": "true", "beam_size": "5", "language": "auto",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Values{"temperature": 0.2, "translate": true, "beam_size": int64(5), "language": "auto"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	got, err = ParseStrings(DriverOllama, map[string]string{
		"stop": `["a","b"]`, "keep_alive": "-1", "format": "json", "think": "false",
	})
	if err != nil {
		t.Fatal(err)
	}
	want = Values{"stop": []string{"a", "b"}, "keep_alive": int64(-1), "format": "json", "think": false}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	for v, s := range map[any]string{int64(5): "5", 0.25: "0.25", true: "true", "x": "x"} {
		if FormatValue(v) != s {
			t.Errorf("FormatValue(%v) = %q", v, FormatValue(v))
		}
	}
	if FormatValue([]string{"a"}) != `["a"]` {
		t.Error("list format")
	}
	if _, err := ParseStrings(DriverOllama, map[string]string{"num_ctx": "big"}); err == nil {
		t.Error("bad int accepted")
	}
}

func TestByPlacement(t *testing.T) {
	got := ByPlacement(DriverOllama, Values{"num_ctx": int64(2048), "keep_alive": "5m", "bogus": 1})
	if len(got[PlacementOptions]) != 1 || len(got[PlacementRequest]) != 1 {
		t.Fatalf("got %v", got)
	}
}

func TestValidateAndIntersectLimits(t *testing.T) {
	if err := ValidateLimits(DriverOllama, Limits{"num_ctx": {Max: p(32768)}, "stop": {Fixed: true}}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []Limits{
		{"nope": {Max: p(1)}},
		{"stop": {Max: p(1)}},
		{"num_ctx": {Min: p(10), Max: p(5)}},
	} {
		if err := ValidateLimits(DriverOllama, l); err == nil {
			t.Errorf("ValidateLimits(%v) succeeded", l)
		}
	}
	got := IntersectLimits(
		Limits{"num_ctx": {Min: p(512), Max: p(32768)}},
		nil,
		Limits{"num_ctx": {Max: p(8192), Fixed: true}, "top_k": {Min: p(1)}},
	)
	if *got["num_ctx"].Min != 512 || *got["num_ctx"].Max != 8192 || !got["num_ctx"].Fixed || *got["top_k"].Min != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestMergeOptions(t *testing.T) {
	tmplDefaults := Values{"num_ctx": 8192, "temperature": 0.7, "keep_alive": "30m"}
	limits := Limits{"num_ctx": {Max: p(16384)}, "temperature": {Max: p(1.5)}, "seed": {Fixed: true}}

	tests := []struct {
		name       string
		deployment Values
		request    Values
		limits     Limits
		ceilings   Limits
		want       Values
		wantErr    string
	}{
		{
			name: "defaults only",
			want: Values{"num_ctx": int64(8192), "temperature": 0.7, "keep_alive": "30m"},
		},
		{
			name:       "deployment overrides template, request overrides both",
			deployment: Values{"num_ctx": 4096, "top_k": 20},
			request:    Values{"temperature": 0.1, "num_predict": 100},
			want:       Values{"num_ctx": int64(4096), "temperature": 0.1, "keep_alive": "30m", "top_k": int64(20), "num_predict": int64(100)},
		},
		{
			name:    "request above limit rejected",
			limits:  Limits{"num_ctx": {Adjustable: true}},
			request: Values{"num_ctx": 32768},
			wantErr: `request: option "num_ctx": value 32768 exceeds the maximum 16384`,
		},
		{
			name:    "unknown request option rejected with allowed list",
			request: Values{"max_tokens": 10},
			wantErr: "allowed:",
		},
		{
			name:    "fixed option cannot be set",
			request: Values{"seed": 42},
			wantErr: "fixed",
		},
		{
			name:       "fixed option may repeat its default",
			deployment: Values{"seed": 7},
			request:    Values{"seed": 7.0},
			want:       Values{"num_ctx": int64(8192), "temperature": 0.7, "keep_alive": "30m", "seed": int64(7)},
		},
		{
			name:     "node ceiling injects num_thread for auto default",
			ceilings: Limits{"num_thread": {Max: p(4)}},
			want:     Values{"num_ctx": int64(8192), "temperature": 0.7, "keep_alive": "30m", "num_thread": int64(4)},
		},
		{
			name:     "request above node ceiling rejected",
			limits:   Limits{"num_thread": {Adjustable: true}},
			ceilings: Limits{"num_thread": {Max: p(4)}},
			request:  Values{"num_thread": 8},
			wantErr:  "exceeds the maximum 4",
		},
		{
			name:     "request auto (0) under ceiling rejected as unlimited",
			limits:   Limits{"num_thread": {Adjustable: true}},
			ceilings: Limits{"num_thread": {Max: p(4)}},
			request:  Values{"num_thread": 0},
			wantErr:  "means unlimited",
		},
		{
			name:       "default above limit is clamped",
			deployment: Values{"num_ctx": 65536},
			want:       Values{"num_ctx": int64(16384), "temperature": 0.7, "keep_alive": "30m"},
		},
		{
			name:    "num_predict limit injects max and rejects -1",
			limits:  Limits{"num_predict": {Max: p(256)}},
			request: Values{"num_predict": -1},
			wantErr: "means unlimited",
		},
		{
			name:   "num_predict limit injected when absent",
			limits: Limits{"num_predict": {Max: p(256)}},
			want:   Values{"num_ctx": int64(8192), "temperature": 0.7, "keep_alive": "30m", "num_predict": int64(256)},
		},
		{
			name:    "keep_alive forever rejected under max",
			limits:  Limits{"keep_alive": {Max: p(3600), Adjustable: true}},
			request: Values{"keep_alive": -1},
			wantErr: "forever",
		},
		{
			name:    "keep_alive duration bound",
			limits:  Limits{"keep_alive": {Max: p(3600), Adjustable: true}},
			request: Values{"keep_alive": "2h"},
			wantErr: "exceeds the maximum 3600",
		},
		{
			name:    "deployment-level option rejected per request (M4)",
			request: Values{"num_ctx": 4096},
			wantErr: "set per deployment",
		},
		{
			name:    "every load-time option and keep_alive is deployment-level",
			request: Values{"num_batch": 64},
			wantErr: "set per deployment",
		},
		{
			name:    "keep_alive not adjustable by default",
			request: Values{"keep_alive": "1m"},
			wantErr: "set per deployment",
		},
		{
			name:    "deployment-level option may repeat its effective value",
			request: Values{"num_ctx": 8192, "keep_alive": "30m"},
			want:    Values{"num_ctx": int64(8192), "temperature": 0.7, "keep_alive": "30m"},
		},
		{
			name:    "adjustable deployment-level option within bounds",
			limits:  Limits{"num_ctx": {Adjustable: true}, "keep_alive": {Adjustable: true}},
			request: Values{"num_ctx": 4096, "keep_alive": "1m"},
			want:    Values{"num_ctx": int64(4096), "temperature": 0.7, "keep_alive": "1m"},
		},
		{
			name:    "keep_alive forever never allowed per request, even adjustable without max",
			limits:  Limits{"keep_alive": {Adjustable: true}},
			request: Values{"keep_alive": "-1s"},
			wantErr: "forever",
		},
		{
			name:    "adjustable keep_alive without max capped at 24h",
			limits:  Limits{"keep_alive": {Adjustable: true}},
			request: Values{"keep_alive": "87600h"},
			wantErr: "exceeds the maximum 86400",
		},
		{
			name:    "adjustable keep_alive without max: 24h accepted",
			limits:  Limits{"keep_alive": {Adjustable: true}},
			request: Values{"keep_alive": 86400},
			want:    Values{"num_ctx": int64(8192), "temperature": 0.7, "keep_alive": int64(86400)},
		},
		{
			name:    "explicit keep_alive max overrides the 24h default",
			limits:  Limits{"keep_alive": {Adjustable: true, Max: p(172800)}},
			request: Values{"keep_alive": "48h"},
			want:    Values{"num_ctx": int64(8192), "temperature": 0.7, "keep_alive": "48h"},
		},
		{
			name:       "invalid deployment default reported with layer",
			deployment: Values{"temperature": "warm"},
			wantErr:    "deployment defaults:",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := IntersectLimits(limits, tt.limits)
			got, err := MergeOptions(DriverOllama, tmplDefaults, tt.deployment, tt.request, l, tt.ceilings)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("got  %#v\nwant %#v", got, tt.want)
			}
		})
	}
}

// M4: request ceilings bound adjustable request values only, never the
// inherited defaults.
func TestMergeRequestCeilings(t *testing.T) {
	l := Limits{"num_ctx": {Max: p(65536), Adjustable: true}}
	rc := Limits{"num_ctx": {Max: p(16384)}}
	got, err := MergeRequest(DriverOllama, Values{"num_ctx": 32768}, nil, nil, l, nil, rc)
	if err != nil || got["num_ctx"] != int64(32768) {
		t.Fatalf("default changed by request ceiling: %v %v", got, err)
	}
	if _, err := MergeRequest(DriverOllama, nil, nil, Values{"num_ctx": 20000}, l, nil, rc); err == nil || !strings.Contains(err.Error(), "exceeds the maximum 16384") {
		t.Fatalf("request above ceiling: %v", err)
	}
	if _, err := MergeRequest(DriverOllama, nil, nil, Values{"num_ctx": 16384}, l, nil, rc); err != nil {
		t.Fatal(err)
	}
}

func TestValidateAdjustable(t *testing.T) {
	if err := ValidateLimits(DriverOllama, Limits{"num_ctx": {Adjustable: true, Max: p(8192)}}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateLimits(DriverOllama, Limits{"temperature": {Adjustable: true}}); err == nil {
		t.Fatal("adjustable on a request option accepted")
	}
	if err := ValidateLimits(DriverOllama, Limits{"num_ctx": {Adjustable: true, Fixed: true}}); err == nil {
		t.Fatal("fixed+adjustable accepted")
	}
	want := []string{"keep_alive", "main_gpu", "num_batch", "num_ctx", "num_gpu", "num_thread", "use_mmap"}
	if got := DeploymentLevelNames(DriverOllama); !reflect.DeepEqual(got, want) {
		t.Fatalf("deployment-level options %v", got)
	}
}

func TestValidateDefaults(t *testing.T) {
	l := Limits{"num_ctx": {Max: p(4096)}}
	if err := ValidateDefaults(DriverOllama, Values{"num_ctx": 4096}, l); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDefaults(DriverOllama, Values{"num_ctx": 8192}, l); err == nil {
		t.Fatal("default above limit accepted")
	}
}

func TestJSONSchema(t *testing.T) {
	s, err := JSONSchema(DriverOllama,
		Values{"num_ctx": 8192, "seed": 3},
		Limits{"num_ctx": {Max: p(16384)}, "seed": {Fixed: true}, "num_predict": {Max: p(512)}, "use_mmap": {Fixed: true}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Schema     string                    `json:"$schema"`
		Type       string                    `json:"type"`
		AddProps   bool                      `json:"additionalProperties"`
		Properties map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Schema != JSONSchemaDialect || doc.Type != "object" || doc.AddProps {
		t.Fatalf("bad header: %s", b)
	}
	nc := doc.Properties["num_ctx"]
	if nc["type"] != "integer" || nc["maximum"] != 16384.0 || nc["minimum"] != 128.0 || nc["default"] != 8192.0 {
		t.Errorf("num_ctx = %v", nc)
	}
	if doc.Properties["seed"]["const"] != 3.0 {
		t.Errorf("seed = %v", doc.Properties["seed"])
	}
	if _, ok := doc.Properties["use_mmap"]; ok {
		t.Error("fixed option without default must be omitted")
	}
	np := doc.Properties["num_predict"]
	if np["minimum"] != 0.0 || np["maximum"] != 512.0 || np["default"] != 512.0 {
		t.Errorf("num_predict = %v", np)
	}
	if doc.Properties["temperature"]["default"] != 0.8 {
		t.Errorf("temperature default = %v", doc.Properties["temperature"]["default"])
	}
	if len(doc.Properties) != len(Specs(DriverOllama))-1 {
		t.Errorf("got %d properties", len(doc.Properties))
	}
	if doc.Properties["num_ctx"]["x-modelbox-deployment-level"] != true {
		t.Errorf("num_ctx not marked deployment-level: %v", nc)
	}
	if _, err := JSONSchema(DriverWhisperCPP, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := JSONSchema(DriverWhisperCPP, Values{"bogus": 1}, nil); err == nil {
		t.Fatal("invalid defaults accepted")
	}
}

// M4: in the request schema deployment-level options are const unless the
// deployment marks them adjustable; adjustable ones get request ceilings and
// keep_alive a non-negative minimum.
func TestRequestSchema(t *testing.T) {
	get := func(defaults Values, limits, rc Limits) map[string]map[string]any {
		t.Helper()
		s, err := RequestSchema(DriverOllama, defaults, limits, rc)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(s)
		var doc struct {
			Properties map[string]map[string]any `json:"properties"`
		}
		_ = json.Unmarshal(b, &doc)
		return doc.Properties
	}
	props := get(Values{"num_ctx": 8192, "keep_alive": "10m"}, Limits{"num_ctx": {Max: p(32768)}}, nil)
	if props["num_ctx"]["const"] != 8192.0 || props["keep_alive"]["const"] != "10m" {
		t.Fatalf("deployment-level options not const: %v %v", props["num_ctx"], props["keep_alive"])
	}
	if _, ok := props["num_batch"]["const"]; !ok {
		t.Fatalf("num_batch (backend default) not const: %v", props["num_batch"])
	}
	if _, ok := props["use_mmap"]; ok {
		t.Fatal("use_mmap without default must be omitted")
	}
	if _, ok := props["temperature"]["const"]; ok {
		t.Fatal("request option became const")
	}
	props = get(Values{"num_ctx": 8192}, Limits{"num_ctx": {Max: p(32768), Adjustable: true}, "keep_alive": {Adjustable: true}},
		Limits{"num_ctx": {Max: p(16384)}})
	nc := props["num_ctx"]
	if nc["maximum"] != 16384.0 || nc["default"] != 8192.0 || nc["x-modelbox-adjustable"] != true {
		t.Fatalf("adjustable num_ctx: %v", nc)
	}
	if !strings.Contains(props["keep_alive"]["description"].(string), "at least 0s") {
		t.Fatalf("keep_alive may be negative: %v", props["keep_alive"])
	}
}
