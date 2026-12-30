package main

import (
	"caja-cli/internal/project"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// resolveProjectContext determines which .caja file a command should act
// on. An explicit filePath always wins outright — cajaproj.yml is not even
// looked up — preserving standalone-script behavior byte for byte,
// regardless of whether a manifest happens to sit in the cwd. Only when
// filePath is empty does this look for cajaproj.yml in the current working
// directory; if none is found, filePath comes back empty too and it's up to
// the caller to raise its own existing "--file is required" error.
func resolveProjectContext(filePath string) (resolvedFilePath string, manifest *project.Manifest, err error) {
	if filePath != "" {
		return filePath, nil, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", nil, fmt.Errorf("failed to determine working directory: %w", err)
	}

	m, found, err := project.Load(cwd)
	if err != nil {
		return "", nil, err
	}
	if !found {
		return "", nil, nil
	}

	return filepath.Join(cwd, m.EntryOrDefault()), m, nil
}

// webAppAssetsDir is the folder a static-page project keeps the files
// its pages reference (images, documents, ...). It is mirrored into
// dist/<webAppAssetsDir> on every build so `assets/logo.svg` in a page
// resolves once dist/ is served.
const webAppAssetsDir = "assets"

// copyWebAppAssets mirrors a project's assets into its output, if it has any.
// It makes dist/assets from scratch, so a deleted asset doesn't stay. Pages do
// stay: the script writes them, so they aren't this command's to manage.
func copyWebAppAssets(projectDir string) error {
	src := filepath.Join(projectDir, webAppAssetsDir)
	if _, err := os.Stat(src); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read %s: %w", src, err)
	}
	dst := filepath.Join(projectDir, project.OutputDir, webAppAssetsDir)
	if err := os.RemoveAll(dst); err != nil {
		return fmt.Errorf("failed to clear %s: %w", dst, err)
	}
	return copyDir(src, dst)
}

// copyDir recursively copies the directory tree at src to dst, creating
// dst and any intermediate directories as it goes. Files are copied by
// content (a symlink's target is what lands in dst), which is what a
// static file host would serve anyway.
func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0644)
	})
}
