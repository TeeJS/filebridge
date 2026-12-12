package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/TeeJS/filebridge/v3/internal/browserworker"
)

func vectorText(t *testing.T, value any) string {
	t.Helper()
	if text, ok := value.(string); ok {
		return text
	}
	parts, ok := value.([]any)
	if !ok {
		t.Fatalf("invalid vector text type %T", value)
	}
	var out strings.Builder
	for _, part := range parts {
		if text, ok := part.(string); ok {
			out.WriteString(text)
			continue
		}
		pair, ok := part.([]any)
		if !ok || len(pair) != 2 {
			t.Fatal("invalid repeated vector part")
		}
		text, ok := pair[0].(string)
		if !ok {
			t.Fatal("invalid repeated vector text")
		}
		count, ok := pair[1].(float64)
		if !ok || count < 0 || count > 4096 || float64(int(count)) != count {
			t.Fatal("invalid vector repeat count")
		}
		out.WriteString(strings.Repeat(text, int(count)))
	}
	return out.String()
}
func TestSharedWebPathVectors(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "fixtures", "web-path-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Defaults map[string]any   `json:"defaults"`
		Vectors  []map[string]any `json:"vectors"`
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Vectors) < 50 {
		t.Fatal("shared path coverage missing")
	}
	for _, vector := range fixture.Vectors {
		t.Run(vector["name"].(string), func(t *testing.T) {
			get := func(key string) string {
				value, ok := vector[key]
				if !ok {
					value = fixture.Defaults[key]
				}
				return vectorText(t, value)
			}
			plan := webPlan{Rule: browserworker.Rule{Name: get("site"), PathPattern: get("pattern")}, RunDate: get("date")}
			expected := "unused"
			if value, ok := vector["expect"]; ok {
				expected = vectorText(t, value)
			}
			event := browserworker.Event{Name: get("item"), Collection: get("collection"), RelativeFolder: expected}
			folder, err := resolvedWebFolder(plan, event)
			if invalid, _ := vector["error"].(bool); invalid {
				if err == nil {
					t.Fatal("invalid path input accepted")
				}
				return
			}
			if err != nil || folder != expected {
				t.Fatalf("shared mapping differs: got %q, want %q, error %v", folder, expected, err)
			}
			for _, part := range strings.Split(folder, "/") {
				if len(part) > 240 || utf8.RuneCountInString(part) > 150 {
					t.Fatal("portable component bounds exceeded")
				}
			}
		})
	}
}
