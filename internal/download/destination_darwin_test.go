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
			acl, err := readAccessACL(aclPath)
			if err != nil || len(acl) == 0 {
				t.Fatalf("fixture ACL = %x, %v", acl, err)
			}
			want := acl
			if !existingACL {
				want = nil
			}
			if err := dest.Publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got, err := readAccessACL(final); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("replacement ACL = %x, %v; want %x", got, err, want)
			}
		})
	}
}
