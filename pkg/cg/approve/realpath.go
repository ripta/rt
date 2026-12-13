package approve

import (
	"fmt"
	"os"
	"path/filepath"
)

// maxLinkHops bounds how many symlinks resolveLink follows, matching the depth at which the
// kernel gives up.
const maxLinkHops = 40

// resolveLink follows path when it is a symlink, link by link, and returns the path of the file
// that ends the chain. Only the final component is resolved. A dangling link resolves to the path
// it points at, so a write through it creates the target. A path that is not a symlink, or does not
// exist, comes back as it is.
//
// A rules file can be a symlink into a specs repository. A write must replace the file the link
// names, never the link, and the cross-process lock must sit in the directory of that file.
func resolveLink(path string) (string, error) {
	for range maxLinkHops {
		info, err := os.Lstat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return path, nil
			}
			return "", err
		}

		if info.Mode()&os.ModeSymlink == 0 {
			return path, nil
		}

		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}

		path = target
	}

	return "", fmt.Errorf("resolving %s: too many levels of symbolic links", path)
}
