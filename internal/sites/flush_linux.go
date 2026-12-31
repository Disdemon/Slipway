package sites

import (
	"os"

	"golang.org/x/sys/unix"
)

// flush writes what was changed on the root's file system to the disk.
func flush(root *os.Root) error {
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	return unix.Syncfs(int(d.Fd()))
}

func replace(root *os.Root, from, to string) error { return root.Rename(from, to) }
