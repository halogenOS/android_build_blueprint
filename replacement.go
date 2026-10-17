// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"fmt"
	"path/filepath"
	"slices"
)

// A ReplacedRef refers to the definition registered as Name in the Blueprints file in directory
// Dir, relative to the top of the source tree. MakeName is the name of the definition in Make,
// which can differ from Name. Once the definition is replaced, both names refer to the replacing
// module.
type ReplacedRef struct {
	Dir, Name, MakeName string
}

// A ReplacingModule replaces other definitions, which may differ from it in name and type. Once
// every Blueprints file is parsed, each replaced definition is left out of the build, and its
// names refer to the replacing module. A module created by another module never replaces a
// definition and is never replaced. A definition whose load hooks create modules can neither
// replace another definition nor be replaced.
type ReplacingModule interface {
	// ReplacedRefs returns the definitions replaced by this module.
	ReplacedRefs() ([]ReplacedRef, error)
	// CanReplace returns an error when this module cannot replace the definition replaced, which
	// is referred to by ref.
	CanReplace(ref ReplacedRef, replaced Module) error
	// Replaced records that this module replaces the definition replaced, which sits in namespace.
	// It is called for each replacement once CanReplace accepted all of them.
	Replaced(ref ReplacedRef, replaced Module, namespace Namespace)
}

// A replacement links a definition left out of the build to the definition that replaces it.
type replacement struct {
	replacing, replaced *moduleGroup
	ref                 ReplacedRef
}

// resolveReplacements runs once every Blueprints file is parsed, before the first mutator. It
// leaves each listed definition out of the build and points its names to the replacing module.
func (c *Context) resolveReplacements() []error {
	replacements, errs := c.findReplacements()
	if len(errs) > 0 {
		return errs
	}
	for _, r := range replacements {
		r.replacing.modules.firstModule().logicModule.(ReplacingModule).Replaced(r.ref,
			r.replaced.modules.firstModule().logicModule, r.replaced.namespace)
		c.nameInterface.Replace(ModuleGroup{r.replaced}, ModuleGroup{r.replacing}, r.ref.MakeName)
	}
	c.moduleGroups = slices.DeleteFunc(c.moduleGroups, func(g *moduleGroup) bool {
		_, replaced := replacements[g]
		return replaced
	})
	return c.unreplacedDuplicates()
}

// findReplacements returns the replacements listed by every replacing definition, keyed by the
// replaced definition, or why they cannot be made.
func (c *Context) findReplacements() (map[*moduleGroup]replacement, []error) {
	replacements := make(map[*moduleGroup]replacement)
	var errs []error
	for _, g := range c.moduleGroups {
		pos := g.modules.firstModule().pos
		for _, ref := range g.replaces {
			ref.Dir = filepath.Clean(ref.Dir)
			listed, err := c.listedDefinitions(g, ref)
			if err != nil {
				errs = append(errs, &BlueprintError{Err: err, Pos: pos})
			}
			for _, candidate := range listed {
				if err := checkReplacement(g, ref, candidate, replacements); err != nil {
					errs = append(errs, &BlueprintError{Err: err, Pos: pos})
					continue
				}
				replacements[candidate] = replacement{g, candidate, ref}
			}
		}
	}
	return replacements, errs
}

// listedDefinitions returns the definitions other than replacing that ref refers to: the
// definitions of the name in the listed directory. It fails when that directory has none while
// another directory of the namespace has one. With a definition in the listed directory, another
// definition of the name is a duplicate, which unreplacedDuplicates reports.
func (c *Context) listedDefinitions(replacing *moduleGroup, ref ReplacedRef) ([]*moduleGroup, error) {
	var listed, elsewhere []*moduleGroup
	for _, d := range c.nameInterface.ModulesForReplacement(ModuleGroup{replacing}, ref.Dir, ref.Name) {
		switch {
		case d.moduleGroup == replacing:
		case filepath.Dir(d.modules.firstModule().relBlueprintsFile) == ref.Dir:
			listed = append(listed, d.moduleGroup)
		default:
			elsewhere = append(elsewhere, d.moduleGroup)
		}
	}
	if len(listed) == 0 && len(elsewhere) > 0 {
		return nil, errorPointingAt(fmt.Sprintf("module %q replaces %q in %s, and another definition "+
			"of that name in the same namespace is left in place. List it in replaces as well.",
			replacing.name, ref.Name, ref.Dir), elsewhere[0].modules.firstModule().pos,
			"definition left in place")
	}
	return listed, nil
}

// checkReplacement returns why replacing cannot replace candidate, a definition in the directory
// listed by ref, or nil when it can. replacements contains the replacements found so far.
func checkReplacement(replacing *moduleGroup, ref ReplacedRef, candidate *moduleGroup,
	replacements map[*moduleGroup]replacement) error {

	replaced := candidate.modules.firstModule()
	if len(candidate.replaces) > 0 {
		return errorPointingAt(fmt.Sprintf("module %q cannot replace %q, which replaces other "+
			"definitions itself. Remove the entry from replaces.", replacing.name, candidate.name),
			replaced.pos, "replaced definition here")
	}
	if other, found := replacements[candidate]; found {
		return errorPointingAt(fmt.Sprintf("module %q replaces %q, which module %q replaces already. "+
			"Remove one of the two entries.", replacing.name, candidate.name, other.replacing.name),
			other.replacing.modules.firstModule().pos, "other replacing definition here")
	}
	if creator := replaced.createdBy; creator != nil {
		return errorPointingAt(fmt.Sprintf("module %q cannot replace %q, which module %q creates. "+
			"Remove the entry from replaces.", replacing.name, candidate.name, creator.group.name),
			creator.pos, "creating definition here")
	}
	if creator := moduleWithCreatedModules(replacing, candidate); creator != nil {
		return fmt.Errorf("module %q defined at %s creates other modules in a load hook, so it can "+
			"neither replace another definition nor be replaced. Remove the entry from replaces.",
			creator.group.name, creator.pos)
	}
	return replacing.modules.firstModule().logicModule.(ReplacingModule).CanReplace(ref, replaced.logicModule)
}

// unreplacedDuplicates returns an error for each definition registered under the name of another
// definition in its namespace, when neither of the two replaced the other.
func (c *Context) unreplacedDuplicates() (errs []error) {
	for _, definitions := range c.nameInterface.Duplicates() {
		first := definitions[0].modules.firstModule()
		for _, duplicate := range definitions[1:] {
			errs = append(errs, &BlueprintError{
				Err: errorPointingAt(fmt.Sprintf("module %q already defined", duplicate.name),
					first.pos, "other definition here"),
				Pos: duplicate.modules.firstModule().pos,
			})
		}
	}
	return errs
}

// mayReplace returns whether a second definition of a name is accepted until every Blueprints
// file is parsed, which is the case when one of the two definitions lists replacements.
func mayReplace(a, b *moduleGroup) bool {
	created := a.modules.firstModule().createdBy != nil || b.modules.firstModule().createdBy != nil
	return !created && (len(a.replaces) > 0 || len(b.replaces) > 0)
}

// moduleWithCreatedModules returns the first module of the groups whose load hooks created modules,
// or nil when none created any.
func moduleWithCreatedModules(groups ...*moduleGroup) *moduleInfo {
	for _, g := range groups {
		if m := g.modules.firstModule(); m.loadHooksCreatedModules {
			return m
		}
	}
	return nil
}
