package themes

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEncodePortablePreservesByteBudgetForAmpersands(t *testing.T) {
	rule := `{"selector":".` + strings.Repeat("a", 511) + `","properties":{}}`
	rules := json.RawMessage("[" + strings.Repeat(rule+",", 469) + rule + "]")
	theme := Theme{ThemeSummary: ThemeSummary{
		Name: "Boundary", Site: "moodle.example.org", Author: "Test", Version: "1",
		Description: strings.Repeat("&", 2000),
	}, Rules: rules}
	if _, err := EncodePortable(theme); err != nil {
		t.Fatal(err)
	}
}
