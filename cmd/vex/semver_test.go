package main

import "testing"

func TestSemanticVersionRequirements(t *testing.T) {
	tests := []struct {
		candidate, requirement string
		want                   bool
	}{
		{"1.2.3", "1.2.3", true},
		{"1.2.4", "1.2.3", false},
		{"1.9.9", "^1.2.3", true},
		{"2.0.0", "^1.2.3", false},
		{"0.2.9", "^0.2.3", true},
		{"0.3.0", "^0.2.3", false},
		{"0.0.4", "^0.0.3", false},
		{"1.2.3", "^1.2.3-alpha.2", true},
		{"1.2.3-alpha.10", "^1.2.3-alpha.2", true},
		{"1.2.3-alpha.1", "^1.2.3-alpha.2", false},
		{"1.2.4-alpha.1", "^1.2.3-alpha.2", false},
		{"1.2.3-alpha.2", "^1.2.3", false},
		{"1.2.3+other", "1.2.3+build", false},
	}
	for _, test := range tests {
		t.Run(test.candidate+"_satisfies_"+test.requirement, func(t *testing.T) {
			if got := versionSatisfiesRequirement(test.candidate, test.requirement); got != test.want {
				t.Fatalf("versionSatisfiesRequirement(%q, %q) = %t, want %t", test.candidate, test.requirement, got, test.want)
			}
		})
	}
}

func TestSemanticVersionRejectsMalformedVersions(t *testing.T) {
	for _, version := range []string{
		"", "1.2", "01.2.3", "1.2.3-", "1.2.3+", "1.2.3-alpha..beta",
		"1.2.3-alpha.01", "1.2.3+build..meta", "18446744073709551616.0.0",
	} {
		if _, ok := parseSemanticVersion(version); ok {
			t.Errorf("parseSemanticVersion(%q) accepted malformed SemVer", version)
		}
	}
}
