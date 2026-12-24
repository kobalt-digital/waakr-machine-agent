package agent

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// PRIVACY.md promises to name every main field of a report, and the parts it
// says can be left out have to exist.
func TestThePrivacyPageNamesEveryField(t *testing.T) {
	page, err := os.ReadFile("../../PRIVACY.md")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../contract/tick-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var example map[string]any
	if err = json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, name := range keys(example) {
		if name != "signals" && name != "host" {
			names = append(names, name)
			continue
		}
		for _, field := range keys(example[name]) {
			names = append(names, name+"."+field)
		}
	}
	for _, name := range append(names, parts...) {
		if !strings.Contains(string(page), "`"+name+"`") {
			t.Errorf("PRIVACY.md does not mention %s", name)
		}
	}
}
