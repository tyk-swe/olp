package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPasswordFileMustBeOperatorOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte("a-long-enough-password\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for mode, allowed := range map[os.FileMode]bool{0600: true, 0400: true, 0640: false, 0604: false, 0620: false} {
		// Chmod rather than the creation mode, which the umask narrows.
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		password, err := readPasswordFile(path)
		if allowed && (err != nil || password != "a-long-enough-password") {
			t.Errorf("mode %o: password %q, error %v", mode, password, err)
		} else if !allowed && err == nil {
			t.Errorf("mode %o accepted", mode)
		}
	}
}
