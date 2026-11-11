// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package pathtools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ListFiles returns the paths of the files below dir, or none when dir does not exist.
func ListFiles(fs FileSystem, dir string) ([]string, error) {
	entries, _, err := fs.readDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not list %s: %w", dir, err)
	}
	var files []string
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if !entry.IsDir() {
			files = append(files, path)
			continue
		}
		filesBelow, err := ListFiles(fs, path)
		if err != nil {
			return nil, err
		}
		files = append(files, filesBelow...)
	}
	return files, nil
}
