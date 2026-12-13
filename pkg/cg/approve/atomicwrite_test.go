package approve

import (
	"os"
	"path/filepath"
	"testing"
)

type atomicWriteTest struct {
	Name string
	// Setup builds the tree under root and returns the path to write.
	Setup func(t *testing.T, root string) (path, real string)
	// WantMode is the permission bits the real file must end with.
	WantMode os.FileMode
}

var atomicWriteTests = []atomicWriteTest{
	{
		Name: "plain file keeps its mode",
		Setup: func(t *testing.T, root string) (string, string) {
			path := filepath.Join(root, "rules.yaml")
			writeFileMode(t, path, "old\n", 0o640)

			return path, path
		},
		WantMode: 0o640,
	},
	{
		Name: "symlinked file is written through",
		Setup: func(t *testing.T, root string) (string, string) {
			real := filepath.Join(root, "specs", "rules.yaml")
			writeFileMode(t, real, "old\n", 0o644)

			link := filepath.Join(root, "project", ".claude", "cg.yaml")
			symlink(t, filepath.Join("..", "..", "specs", "rules.yaml"), link)

			return link, real
		},
		WantMode: 0o644,
	},
	{
		Name: "chain of symlinks is written through",
		Setup: func(t *testing.T, root string) (string, string) {
			real := filepath.Join(root, "specs", "rules.yaml")
			writeFileMode(t, real, "old\n", 0o600)

			hop := filepath.Join(root, "hop", "rules.yaml")
			symlink(t, filepath.Join("..", "specs", "rules.yaml"), hop)

			link := filepath.Join(root, "project", "cg.yaml")
			symlink(t, hop, link)

			return link, real
		},
		WantMode: 0o600,
	},
	{
		Name: "dangling symlink creates its target",
		Setup: func(t *testing.T, root string) (string, string) {
			real := filepath.Join(root, "specs", "rules.yaml")
			if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
				t.Fatal(err)
			}

			link := filepath.Join(root, "project", "cg.yaml")
			symlink(t, filepath.Join("..", "specs", "rules.yaml"), link)

			return link, real
		},
		WantMode: 0o600,
	},
}

// TestAtomicWriteFollowsSymlinks pins that a write replaces the file a symlink points at and leaves
// the link in place. Renaming the temp file over the link itself would turn a rules file that lives
// in a specs repository into a private copy, and drop its mode.
func TestAtomicWriteFollowsSymlinks(t *testing.T) {
	t.Parallel()

	for _, test := range atomicWriteTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			path, real := test.Setup(t, t.TempDir())

			if err := atomicWrite(path, []byte("new\n")); err != nil {
				t.Fatalf("atomicWrite: %v", err)
			}

			if path != real {
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatalf("Lstat(%s): %v", path, err)
				}
				if info.Mode()&os.ModeSymlink == 0 {
					t.Errorf("%s is no longer a symlink", path)
				}
			}

			got, err := os.ReadFile(real)
			if err != nil {
				t.Fatalf("reading %s: %v", real, err)
			}
			if string(got) != "new\n" {
				t.Errorf("%s = %q, want the new content", real, got)
			}

			info, err := os.Stat(real)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != test.WantMode {
				t.Errorf("mode = %v, want %v", info.Mode().Perm(), test.WantMode)
			}
		})
	}
}

func writeFileMode(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
