//go:build !linux

package sites

import "os"

// Agents run on Linux; elsewhere this only has to do for tests.

func flush(*os.Root) error { return nil }

// replace takes two steps where a link to a directory cannot be replaced.
func replace(root *os.Root, from, to string) error {
	if err := root.RemoveAll(to); err != nil {
		return err
	}
	return root.Rename(from, to)
}
