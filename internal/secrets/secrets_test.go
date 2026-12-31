package secrets

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolver(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "x")
	_ = os.WriteFile(filepath.Join(dir, "db"), []byte("dsn\n"), 0o600)
	_ = os.WriteFile(outside, []byte("secret"), 0o600)
	_ = os.Symlink(outside, filepath.Join(dir, "link"))
	t.Setenv("FERRY_DSN_A", "a")
	t.Setenv("HOME_SECRET", "no")
	r := Resolver{Dir: dir}
	for ref, want := range map[string]string{"env:FERRY_DSN_A": "a", "file:db": "dsn"} {
		if got, err := r.Get(ref); err != nil || got != want {
			t.Errorf("%s: %q %v", ref, got, err)
		}
	}
	for _, ref := range []string{"env:HOME_SECRET", "file:../x", "file:link", "file:.", "file:missing", "env:FERRY_DSN_NONE", "plain", ""} {
		if v, err := r.Get(ref); err == nil {
			t.Errorf("%s resolved to %q", ref, v)
		}
	}
}
