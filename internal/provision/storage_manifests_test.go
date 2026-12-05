package provision

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Nothing the product deploys may ask for node-local storage: application data
// goes on Ceph (deploy/ceph/no-local-path.yaml refuses it at admission).
func TestNoDeployedManifestAsksForLocalPath(t *testing.T) {
	asks := regexp.MustCompile(`storageClass(Name)?:\s*["']?local-path`)
	seen := 0
	for _, root := range []string{"../../deploy", "../../charts"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			switch filepath.Ext(path) {
			case ".yaml", ".yml", ".sh", ".tpl":
			default:
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			seen++
			for i, line := range strings.Split(string(raw), "\n") {
				if !strings.HasPrefix(strings.TrimSpace(line), "#") && asks.MatchString(line) {
					t.Errorf("%s:%d asks for local-path", path, i+1)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen == 0 {
		t.Fatal("no manifest was read: the paths are wrong")
	}
}
