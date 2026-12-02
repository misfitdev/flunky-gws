package server_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestSDKSuiteAssignment(t *testing.T) {
	raw, err := os.ReadFile("../../.github/sdk-suites.json")
	if err != nil {
		t.Fatal(err)
	}
	var matrix struct {
		Include []struct {
			Suite, Package, Pattern string
		}
	}
	if err := json.Unmarshal(raw, &matrix); err != nil {
		t.Fatal(err)
	}

	type suitePattern struct {
		name    string
		pattern *regexp.Regexp
	}
	var suites []suitePattern
	for _, entry := range matrix.Include {
		if entry.Package != "./internal/server" {
			continue
		}
		pattern, err := regexp.Compile(entry.Pattern)
		if err != nil {
			t.Fatalf("suite %q: %v", entry.Suite, err)
		}
		suites = append(suites, suitePattern{entry.Suite, pattern})
	}

	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), binary, "-test.list=^Test").Output()
	if err != nil {
		t.Fatalf("list server tests: %v", err)
	}
	for name := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		var matched []string
		for _, suite := range suites {
			if suite.pattern.MatchString(name) {
				matched = append(matched, suite.name)
			}
		}
		if len(matched) != 1 {
			t.Errorf("%s matches %d SDK suites %v, want exactly one", name, len(matched), matched)
		}
	}
}
