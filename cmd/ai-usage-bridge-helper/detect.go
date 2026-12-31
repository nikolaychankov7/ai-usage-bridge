package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// detectExecutable finds an installed CLI without relying on a machine-specific
// path. An environment override is honored for advanced setups and tests.
func detectExecutable(name, envName, home string) string {
	if override := os.Getenv(envName); override != "" {
		if isExecutable(override) {
			return override
		}
		return ""
	}
	local := filepath.Join(home, ".local", "bin", name)
	// Prefer a per-user installation to shell wrappers that may depend on the
	// interactive environment and fail with the reader's minimal PATH.
	if isExecutable(local) {
		return local
	}
	// A terminal's PATH can lead to a codex shim that needs that terminal, so
	// use PATH last and get the same CLI as when Finder opens the app.
	if name != "codex" {
		if path := lookPath(name); path != "" {
			return path
		}
	}
	candidates := []string{
		filepath.Join(home, ".bun", "bin", name),
		filepath.Join(home, ".npm-global", "bin", name),
		filepath.Join(home, ".cargo", "bin", name),
		filepath.Join(home, ".volta", "bin", name),
		"/opt/homebrew/bin/" + name,
		"/usr/local/bin/" + name,
		"/usr/bin/" + name,
	}
	for _, path := range candidates {
		if isExecutable(path) {
			return path
		}
	}
	switch name {
	case "claude":
		if path := latestClaudeVersion(home); path != "" {
			return path
		}
		return nodeManagerCLI(home, name)
	case "codex":
		if path := nodeManagerCLI(home, name); path != "" {
			return path
		}
		return lookPath(name)
	}
	return ""
}

func lookPath(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		if resolved, err := filepath.Abs(path); err == nil && isExecutable(resolved) {
			return resolved
		}
	}
	return ""
}

func latestClaudeVersion(home string) string {
	dir := filepath.Join(home, ".local", "share", "claude", "versions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var latest string
	var latestVersion [3]uint64
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		version, ok := releaseVersion(entry.Name())
		if !ok || latest != "" && slices.Compare(version[:], latestVersion[:]) <= 0 {
			continue
		}
		if path := filepath.Join(dir, entry.Name()); isExecutable(path) {
			latest, latestVersion = path, version
		}
	}
	return latest
}

// nodeManagerCLI finds npm installs that Finder's PATH lacks.
func nodeManagerCLI(home, name string) string {
	for _, root := range []struct{ dir, bin string }{
		{".nvm/versions/node", "bin"},
		{".local/share/fnm/node-versions", "installation/bin"},
		{"Library/Application Support/fnm/node-versions", "installation/bin"},
		{".asdf/installs/nodejs", "bin"},
		{".local/share/mise/installs/node", "bin"},
	} {
		dir := filepath.Join(home, root.dir)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		var latest string
		var latestVersion [3]uint64
		for _, entry := range entries {
			version, ok := releaseVersion(strings.TrimPrefix(entry.Name(), "v"))
			if !ok || latest != "" && slices.Compare(version[:], latestVersion[:]) <= 0 {
				continue
			}
			if path := filepath.Join(dir, entry.Name(), root.bin, name); isExecutable(path) {
				latest, latestVersion = path, version
			}
		}
		if latest != "" {
			return latest
		}
	}
	return ""
}

func releaseVersion(name string) ([3]uint64, bool) {
	var version [3]uint64
	parts := strings.Split(name, ".")
	if len(parts) != len(version) {
		return version, false
	}
	for i, part := range parts {
		value, err := strconv.ParseUint(part, 10, 64)
		if err != nil {
			return version, false
		}
		version[i] = value
	}
	return version, true
}

func isExecutable(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}
