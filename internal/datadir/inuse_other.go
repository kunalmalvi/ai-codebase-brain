//go:build windows || plan9

package datadir

// indexInUse always reports false here. On Windows a running server keeps
// files open inside the folder, and Windows refuses to rename a folder with
// open files, so the rename fails safely and the old folder stays in use.
func indexInUse(string) bool {
	return false
}
