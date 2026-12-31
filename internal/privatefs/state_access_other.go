//go:build !darwin

package privatefs

import "os"

// The macOS probe checks Darwin ACLs separately. Other Unix builds use
// the ownership and mode checks in store.go.
func aclAllowed(*os.File, bool) bool { return true }
