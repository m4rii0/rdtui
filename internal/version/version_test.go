package version

import "testing"

func TestCurrentPrefersEmbeddedReleaseVersion(t *testing.T) {
	got := current(" v1.2.3 ", func() string {
		t.Fatal("release version should not consult build metadata")
		return ""
	})
	if got != "v1.2.3" {
		t.Fatalf("current = %q, want v1.2.3", got)
	}
}

func TestCurrentFallsBackToModuleVersion(t *testing.T) {
	got := current("dev", func() string { return "v1.2.3" })
	if got != "v1.2.3" {
		t.Fatalf("current = %q, want v1.2.3", got)
	}
}

func TestCurrentKeepsDevForLocalBuilds(t *testing.T) {
	tests := []struct {
		embedded string
		module   string
	}{
		{"dev", ""},
		{"dev", "(devel)"},
		{"", "(devel)"},
	}

	for _, tt := range tests {
		got := current(tt.embedded, func() string { return tt.module })
		if got != "dev" {
			t.Fatalf("current(%q, %q) = %q, want dev", tt.embedded, tt.module, got)
		}
	}
}
