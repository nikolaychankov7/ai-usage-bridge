// Package childpath builds the PATH given to the provider CLIs.
package childpath

import (
	"os"
	"path/filepath"
)

// For lets an npm-installed CLI find the node it was installed with.
func For(executable string) string {
	const minimal = "/usr/bin:/bin:/usr/sbin:/sbin"
	dir := filepath.Dir(executable)
	if info, err := os.Stat(filepath.Join(dir, "node")); err != nil || !info.Mode().IsRegular() {
		return minimal
	}
	return dir + ":" + minimal
}
