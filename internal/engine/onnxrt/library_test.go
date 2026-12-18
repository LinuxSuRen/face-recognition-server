//go:build cgo

package onnxrt

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLibraryNameFor(t *testing.T) {
	cases := map[string]string{
		"linux":   "libonnxruntime.so",
		"darwin":  "libonnxruntime.dylib",
		"windows": "onnxruntime.dll",
	}
	for goos, want := range cases {
		if got := libraryNameFor(goos); got != want {
			t.Fatalf("libraryNameFor(%q) = %q, want %q", goos, got, want)
		}
	}
}

func TestLibraryCandidatesPreferVendoredCopies(t *testing.T) {
	root := t.TempDir()
	name := libraryNameFor(runtime.GOOS)

	// an archive provisioned by `make ort` under third_party
	archiveDir := filepath.Join(root, "third_party", "onnxruntime-1.31.0", "lib")
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		t.Fatalf("creating archive dir: %v", err)
	}
	archiveLib := filepath.Join(archiveDir, name)
	if err := os.WriteFile(archiveLib, []byte("lib"), 0o644); err != nil {
		t.Fatalf("writing fake lib: %v", err)
	}

	candidates := libraryCandidates(runtime.GOOS, "", root)
	vendoredIdx, systemIdx := -1, -1
	for i, candidate := range candidates {
		if candidate == archiveLib {
			vendoredIdx = i
		}
		if candidate == filepath.Join("/usr/lib", name) {
			systemIdx = i
		}
	}
	if vendoredIdx < 0 {
		t.Fatalf("third_party candidates missing: %v", candidates)
	}
	if systemIdx >= 0 && vendoredIdx > systemIdx {
		t.Fatalf("the vendored copy must win over system directories: %v", candidates)
	}
	if found := firstExisting(candidates); found != archiveLib {
		t.Fatalf("firstExisting = %q, want %q", found, archiveLib)
	}

	// ./onnxruntime-lib (created by the provisioning script) has priority
	linkDir := filepath.Join(root, "onnxruntime-lib")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatalf("creating link dir: %v", err)
	}
	linkLib := filepath.Join(linkDir, name)
	if err := os.WriteFile(linkLib, []byte("lib"), 0o644); err != nil {
		t.Fatalf("writing link lib: %v", err)
	}
	if found := firstExisting(libraryCandidates(runtime.GOOS, "", root)); found != linkLib {
		t.Fatalf("./onnxruntime-lib must win: got %q, want %q", found, linkLib)
	}
}

func TestResolveLibraryPathHonorsEnvOverride(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "custom.so")
	t.Setenv(LibraryPathEnv, custom)
	path, searched := resolveLibraryPath()
	if path != custom {
		t.Fatalf("path = %q, want the env override", path)
	}
	if len(searched) != 1 || searched[0] != custom {
		t.Fatalf("searched = %v, want only the override", searched)
	}
}

func TestResolveLibraryPathFindsTheProvisionedCopy(t *testing.T) {
	root := t.TempDir()
	name := libraryNameFor(runtime.GOOS)
	target := filepath.Join(root, "third_party", "onnxruntime-9.9.9", "lib", name)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("creating third_party dir: %v", err)
	}
	if err := os.WriteFile(target, []byte("lib"), 0o644); err != nil {
		t.Fatalf("writing fake lib: %v", err)
	}
	t.Chdir(root)
	t.Setenv(LibraryPathEnv, "")
	path, searched := resolveLibraryPath()
	if path != target {
		t.Fatalf("path = %q, want %q (searched %v)", path, target, searched)
	}
}

func TestResolveLibraryPathReportsCandidatesWhenMissing(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv(LibraryPathEnv, "")
	path, searched := resolveLibraryPath()
	if path != libraryNameFor(runtime.GOOS) {
		t.Fatalf("fallback path = %q, want the bare library name", path)
	}
	if len(searched) < 2 {
		t.Fatalf("diagnostics must list the searched paths, got %v", searched)
	}
	found := false
	for _, candidate := range searched {
		if candidate == filepath.Join(root, "onnxruntime-lib", libraryNameFor(runtime.GOOS)) {
			found = true
		}
	}
	if !found {
		t.Fatalf("./onnxruntime-lib candidate missing from diagnostics: %v", searched)
	}
}

func TestFirstExistingIgnoresDirectories(t *testing.T) {
	root := t.TempDir()
	if got := firstExisting([]string{root}); got != "" {
		t.Fatalf("directories must not count as a library: %q", got)
	}
}
