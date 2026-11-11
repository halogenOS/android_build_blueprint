// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"bufio"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/blueprint/parallel"
	"github.com/google/blueprint/pathtools"
)

// ModuleNinjaDir returns the directory next to ninjaFile that contains the module actions, in one
// ninja file per group of source directories.
func ModuleNinjaDir(ninjaFile string) string {
	return ninjaFile + ".modules"
}

// ListModuleNinjaFiles returns the ninja files of module actions below ModuleNinjaDir(ninjaFile),
// or none when that directory does not exist.
func ListModuleNinjaFiles(ninjaFile string) ([]string, error) {
	return pathtools.ListFiles(pathtools.OsFs, ModuleNinjaDir(ninjaFile))
}

// moduleNinjaGroupName is a group of source directories whose modules have their actions in one
// ninja file. It is a path below the source directory that a ninja file can contain unescaped.
type moduleNinjaGroupName string

// ninjaPathSyntax contains the characters that end a path in a ninja file or start an escape in it.
// A path with "|" cannot be written into a ninja file at all.
const ninjaPathSyntax = " $:|\n\r"

// moduleNinjaGroup returns the group of source directories whose ninja file contains the actions
// of module: the first two components of the directory that contains the blueprint file defining
// module, or the whole directory when it has fewer.
func moduleNinjaGroup(module *moduleInfo) (moduleNinjaGroupName, error) {
	separator := string(filepath.Separator)
	first, rest, _ := strings.Cut(filepath.Dir(module.relBlueprintsFile), separator)
	second, _, _ := strings.Cut(rest, separator)
	group := filepath.Join(first, second)
	switch {
	case !filepath.IsLocal(group):
		return "", fmt.Errorf("module %q is defined in %s, outside the source directory: "+
			"move that file below the source directory", module.Name(), module.relBlueprintsFile)
	case strings.ContainsAny(group, ninjaPathSyntax):
		return "", fmt.Errorf("module %q is defined in %s, and the directory %s has one of the "+
			"characters %q that ninja reads as syntax in a path: rename the directory",
			module.Name(), module.relBlueprintsFile, group, ninjaPathSyntax)
	}
	return moduleNinjaGroupName(group), nil
}

// moduleNinjaFile returns the ninja file below dir that contains the actions of the modules of
// group.
func moduleNinjaFile(dir string, group moduleNinjaGroupName) string {
	return filepath.Join(dir, string(group), "build.ninja")
}

// writeModuleNinjaFiles writes the actions of modules into one ninja file per group of source
// directories below dir, includes the files from nw in group order, and removes the files below
// dir that do not belong to any group. A file whose content did not change is not written.
func (c *Context) writeModuleNinjaFiles(nw *ninjaWriter, modules []*moduleInfo, dir string) error {
	modulesByGroup := make(map[moduleNinjaGroupName][]*moduleInfo)
	for _, module := range modules {
		group, err := moduleNinjaGroup(module)
		if err != nil {
			return err
		}
		modulesByGroup[group] = append(modulesByGroup[group], module)
	}
	groups := slices.Sorted(maps.Keys(modulesByGroup))
	files := make([]string, len(groups))
	for i, group := range groups {
		files[i] = moduleNinjaFile(dir, group)
	}

	buffers := newModuleTextBuffers()
	err := parallel.RunLimited(pathtools.MaxOpenReplaceIfChangedWriters(c.fs), len(groups), func(i int) error {
		return c.writeModuleNinjaFile(JoinPath(c.SrcDir(), files[i]), modulesByGroup[groups[i]], buffers)
	})
	if err != nil {
		return err
	}

	moduleNinjaFiles := make(map[string]bool, len(files))
	for _, file := range files {
		moduleNinjaFiles[JoinPath(c.SrcDir(), file)] = true
		if err := nw.Subninja(file); err != nil {
			return err
		}
	}
	filesInDir, err := pathtools.ListFiles(c.fs, JoinPath(c.SrcDir(), dir))
	if err != nil {
		return err
	}
	for _, file := range filesInDir {
		if moduleNinjaFiles[file] {
			continue
		}
		if err := c.fs.Remove(file); err != nil {
			return fmt.Errorf("could not remove %s, which does not belong to any group of modules: %w", file, err)
		}
	}
	return nil
}

// writeModuleNinjaFile writes the actions of modules into file, replacing file only when its
// content changes.
func (c *Context) writeModuleNinjaFile(file string, modules []*moduleInfo, buffers *moduleTextBuffers) (err error) {
	if err := c.fs.MkdirAll(filepath.Dir(file), 0777); err != nil {
		return fmt.Errorf("could not create the directory of module ninja file %s: %w", file, err)
	}
	f, err := pathtools.OpenWithReplaceIfChanged(c.fs, file)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()
	buffered := bufio.NewWriterSize(f, fileBufferSize)
	if err := c.writeIncrementalModules(modules, buffered, buffers); err != nil {
		return fmt.Errorf("could not write module ninja file %s: %w", file, err)
	}
	if err := buffered.Flush(); err != nil {
		return err
	}
	return f.Commit()
}
