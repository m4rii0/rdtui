package download

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDarwinReplacementRetainsTheDestinationACL(t *testing.T) {
	for _, existingACL := range []bool{true, false} {
		name := "discard staged ACL"
		if existingACL {
			name = "preserve destination ACL"
		}
		t.Run(name, func(t *testing.T) {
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
			if !existingACL {
				aclPath = dest.Path()
			}
			// A deny ACE must survive even though the file's owner can read it
			// according to the mode bits. Use chmod independently to set it up.
			if out, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", "everyone deny read", aclPath).CombinedOutput(); err != nil {
				t.Fatalf("install ACL: %v: %s", err, out)
			}
			if err := dest.Publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			listing, err := exec.CommandContext(t.Context(), "/bin/ls", "-lde", final).CombinedOutput()
			if err != nil || bytes.Contains(listing, []byte("everyone deny read")) != existingACL {
				t.Fatalf("published ACL (want everyone deny read=%v): %s, %v", existingACL, listing, err)
			}
		})
	}
}
