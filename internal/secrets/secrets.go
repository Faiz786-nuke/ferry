// Package secrets turns references into values. Values never reach the control
// database, the API or the logs.
package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Resolver reads secrets from FERRY_DSN_ variables or from files in one directory.
type Resolver struct{ Dir string }

// Get resolves "env:FERRY_DSN_X" or "file:name".
func (r Resolver) Get(ref string) (string, error) {
	kind, name, _ := strings.Cut(ref, ":")
	var v string
	switch {
	case kind == "env" && strings.HasPrefix(name, "FERRY_DSN_"):
		v = os.Getenv(name)
	case kind == "file" && r.Dir != "" && name == filepath.Base(name) && !strings.HasPrefix(name, "."):
		root, err := os.OpenRoot(r.Dir) // refuses paths and links that leave the directory
		if err != nil {
			return "", errors.New("secrets directory is not readable")
		}
		defer root.Close()
		b, err := root.ReadFile(name)
		if err != nil {
			return "", fmt.Errorf("secret %s is not readable", ref)
		}
		v = strings.TrimSpace(string(b))
	default:
		return "", fmt.Errorf("invalid secret reference %q", ref)
	}
	if v == "" {
		return "", fmt.Errorf("secret %s is empty", ref)
	}
	return v, nil
}
