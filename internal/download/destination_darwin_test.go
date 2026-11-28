package download

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDarwinReplacementDiscardsAccessACLs(t *testing.T) {
	for _, source := range []string{"destination", "staged"} {
		t.Run(source, func(t *testing.T) {
			final := filepath.Join(t.TempDir(), "file")
			dest, err := StageDestination(final, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = dest.Cleanup() })
			for _, path := range []string{final, dest.Path()} {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			aclPath := final
			if source == "staged" {
				aclPath = dest.Path()
			}
			// Test independently of the Darwin ACL setter used by Publish.
			if out, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone allow read", aclPath).CombinedOutput(); err != nil {
				t.Fatalf("install ACL: %v: %s", err, out)
			}
			if err := dest.Publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			listing, err := exec.CommandContext(t.Context(), "/bin/ls", "-lde", final).CombinedOutput()
			if err != nil || bytes.Contains(listing, []byte("everyone allow read")) {
				t.Fatalf("replacement should have no ACL: %s, %v", listing, err)
			}
		})
	}
}
