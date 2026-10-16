// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"fmt"
	"path/filepath"
	"slices"
)

// A ReplacingModule can replace another definition of its name and type. ReplacedDirs returns
// the directories, relative to the top of the source tree, in which a Blueprints file may
// contain that definition. A module created by another module never replaces a definition and
// is never replaced. A definition whose load hooks create modules can neither replace another
// definition nor be replaced.
type ReplacingModule interface {
	ReplacedDirs() []string
}

// A replacement links the definition that took a name to the definition of that name that it
// replaced.
type replacement struct {
	replacing, replaced *moduleGroup
}

// findReplacement returns the replacement between the definition registered under a name and
// an added definition of that name, or nil when neither replaces the other. A name is replaced
// once at most. A module created by another module never takes part. The replaced definition
// lists no directory, so two definitions that list each other fail.
func findReplacement(existing, added *moduleGroup) *replacement {
	existingModule, addedModule := existing.modules.firstModule(), added.modules.firstModule()
	if existing.replacement != nil || existingModule.createdBy != nil || addedModule.createdBy != nil {
		return nil
	}
	switch {
	case listsDirectoryOf(addedModule, existingModule) && len(replacedDirs(existingModule)) == 0:
		return &replacement{replacing: added, replaced: existing}
	case listsDirectoryOf(existingModule, addedModule) && len(replacedDirs(addedModule)) == 0:
		return &replacement{replacing: existing, replaced: added}
	}
	return nil
}

// conflict returns why the two definitions linked by r cannot replace each other, or nil when
// they can. The second line of the error points at existing, the definition registered first.
func (r *replacement) conflict(existing *moduleGroup) error {
	replacing, replaced := r.replacing.modules.firstModule(), r.replaced.modules.firstModule()
	pos := existing.modules.firstModule().pos
	label := "replaced definition here"
	if existing == r.replacing {
		label = "replacing definition here"
	}

	if replacing.typeName != replaced.typeName {
		return errorPointingAt(fmt.Sprintf("module %q of type %s replaces a module of type %s",
			r.replacing.name, replacing.typeName, replaced.typeName), pos, label)
	}
	if creator := r.moduleWithCreatedModules(); creator != nil {
		return errorPointingAt(fmt.Sprintf("module %q defined at %s creates other modules in a "+
			"load hook, so it can neither replace another definition nor be replaced. Rename one "+
			"of the two definitions, or remove one of them.", r.replacing.name, creator.pos), pos, label)
	}
	return nil
}

// moduleWithCreatedModules returns the definition linked by r whose load hooks created modules, or
// nil when neither created any.
func (r *replacement) moduleWithCreatedModules() *moduleInfo {
	for _, g := range []*moduleGroup{r.replacing, r.replaced} {
		if m := g.modules.firstModule(); m.loadHooksCreatedModules {
			return m
		}
	}
	return nil
}

// listsDirectoryOf returns whether a lists the directory in which b sits among the directories
// it replaces.
func listsDirectoryOf(a, b *moduleInfo) bool {
	return slices.Contains(replacedDirs(a), filepath.Dir(b.relBlueprintsFile))
}

func replacedDirs(m *moduleInfo) []string {
	if r, ok := m.logicModule.(ReplacingModule); ok {
		return r.ReplacedDirs()
	}
	return nil
}
