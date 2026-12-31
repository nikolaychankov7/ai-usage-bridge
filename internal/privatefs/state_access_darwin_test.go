package privatefs

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStateParentAcceptsOnlyDeleteDenial(t *testing.T) {
	parent := t.TempDir()
	state := filepath.Join(parent, "state")
	chmod := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("/bin/chmod", args...).CombinedOutput(); err != nil {
			t.Fatalf("chmod: %v: %s", err, out)
		}
	}

	chmod("+a", "everyone deny delete", parent)
	t.Cleanup(func() { chmod("-N", parent) })
	store, err := Open(state)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()

	chmod("+a", "everyone deny delete", state)
	if _, err := Open(state); !errors.Is(err, ErrState) {
		t.Fatalf("state directory with ACL: got %v, want %v", err, ErrState)
	}
	chmod("-N", state)

	chmod("+a", "everyone allow add_file", parent)
	if _, err := Open(state); !errors.Is(err, ErrParent) {
		t.Fatalf("granting parent ACL: got %v, want %v", err, ErrParent)
	}
}
