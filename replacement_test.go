// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

type replacingProperties struct {
	Name string
	// Entries written as "<directory>:<name>".
	Replaces []string
	// The name of a module created by a load hook, when set.
	Create string
	// CanReplace fails for a replaced module with this property set.
	Irreplaceable bool
}

type replacingModule struct {
	baseTestModule
	properties replacingProperties
	// The entries passed to Replaced.
	replaced []ReplacedRef
}

func newReplacingModule() (Module, []interface{}) {
	m := &replacingModule{}
	AddLoadHook(m, func(ctx LoadHookContext) {
		if m.properties.Create != "" {
			ctx.CreateModule(newReplacingModule, "replacing_module", &replacingProperties{Name: m.properties.Create})
		}
	})
	return m, []interface{}{&m.baseTestModule.properties, &m.properties}
}

func (m *replacingModule) Name() string {
	return m.properties.Name
}

func (m *replacingModule) ReplacedRefs() ([]ReplacedRef, error) {
	var refs []ReplacedRef
	for _, entry := range m.properties.Replaces {
		dir, name, found := strings.Cut(entry, ":")
		if !found {
			return nil, fmt.Errorf("replaces: %q has no colon", entry)
		}
		refs = append(refs, ReplacedRef{Dir: dir, Name: name, MakeName: name})
	}
	return refs, nil
}

func (m *replacingModule) CanReplace(ref ReplacedRef, replaced Module) error {
	if replaced.(*replacingModule).properties.Irreplaceable {
		return fmt.Errorf("module %q fails to replace %q", m.properties.Name, ref.Name)
	}
	return nil
}

func (m *replacingModule) Replaced(ref ReplacedRef, replaced Module, namespace Namespace) {
	m.replaced = append(m.replaced, ref)
}

// createReplacingMutator lets the module named "creator" create a module named "lib" that lists
// the module "lib" in the directory "a" as replaced.
func createReplacingMutator(ctx BottomUpMutatorContext) {
	if ctx.ModuleName() != "creator" {
		return
	}
	ctx.CreateModule(newReplacingModule, "replacing_module", &replacingProperties{Name: "lib", Replaces: []string{"a:lib"}})
}

// parseReplacements parses the given Blueprints files and resolves dependencies. It returns the
// context, the errors, and the sorted list of modules that a mutator visited, each written as
// "<name> in <Blueprints file>".
// A directory is parsed after its parent directory, so the files of deeper directories arrive
// later.
func parseReplacements(t *testing.T, files map[string]string) (*Context, []string, []error) {
	t.Helper()
	mockFs := make(map[string][]byte, len(files))
	fileList := make([]string, 0, len(files))
	for name, text := range files {
		mockFs[name] = []byte(text)
		fileList = append(fileList, name)
	}

	ctx := NewContext()
	ctx.MockFileSystem(mockFs)
	ctx.RegisterModuleType("replacing_module", newReplacingModule)
	ctx.RegisterModuleType("other_replacing_module", newReplacingModule)
	ctx.RegisterBottomUpMutator("deps", depsMutator)
	ctx.RegisterBottomUpMutator("create", createReplacingMutator).UsesCreateModule()

	var lock sync.Mutex
	var visited []string
	ctx.RegisterBottomUpMutator("record", func(mctx BottomUpMutatorContext) {
		lock.Lock()
		defer lock.Unlock()
		visited = append(visited, mctx.ModuleName()+" in "+mctx.BlueprintsFile())
	})

	_, errs := ctx.ParseFileList(".", fileList, nil)
	if len(errs) == 0 {
		_, errs = ctx.ResolveDependencies(nil)
	}
	sort.Strings(visited)
	return ctx, visited, errs
}

func TestReplacement(t *testing.T) {
	testCases := []struct {
		name  string
		files map[string]string
		// The Blueprints file of the replacing definition.
		replacing string
		// The names that refer to the replacing definition.
		names   []string
		visited []string
	}{
		{
			name: "same name, replaced definition arrives first",
			files: map[string]string{
				"Android.bp":     `replacing_module { name: "user", deps: ["lib"] }`,
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a:lib"] }`,
			},
			replacing: "a/b/Android.bp",
			names:     []string{"lib"},
			visited:   []string{"lib in a/b/Android.bp", "user in Android.bp"},
		},
		{
			name: "same name, replacing definition arrives first",
			files: map[string]string{
				"Android.bp":     `replacing_module { name: "user", deps: ["lib"] }`,
				"a/Android.bp":   `replacing_module { name: "lib", replaces: ["a/b:lib"] }`,
				"a/b/Android.bp": `replacing_module { name: "lib" }`,
			},
			replacing: "a/Android.bp",
			names:     []string{"lib"},
			visited:   []string{"lib in a/Android.bp", "user in Android.bp"},
		},
		{
			name: "other name and type, replaced definition arrives first",
			files: map[string]string{
				"Android.bp":     `replacing_module { name: "user", deps: ["lib"] }`,
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `other_replacing_module { name: "newlib", replaces: ["a:lib"] }`,
			},
			replacing: "a/b/Android.bp",
			names:     []string{"lib", "newlib"},
			visited:   []string{"newlib in a/b/Android.bp", "user in Android.bp"},
		},
		{
			name: "other name and type, replacing definition arrives first",
			files: map[string]string{
				"Android.bp":     `replacing_module { name: "user", deps: ["lib"] }`,
				"a/Android.bp":   `other_replacing_module { name: "newlib", replaces: ["a/b:lib"] }`,
				"a/b/Android.bp": `replacing_module { name: "lib" }`,
			},
			replacing: "a/Android.bp",
			names:     []string{"lib", "newlib"},
			visited:   []string{"newlib in a/Android.bp", "user in Android.bp"},
		},
		{
			name: "directory written with a trailing slash",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a/:lib"] }`,
			},
			replacing: "a/b/Android.bp",
			names:     []string{"lib"},
			visited:   []string{"lib in a/b/Android.bp"},
		},
		{
			name: "listed directory defines no module of the name",
			files: map[string]string{
				"a/Android.bp": `replacing_module { name: "lib", replaces: ["c:lib"] }`,
			},
			replacing: "a/Android.bp",
			names:     []string{"lib"},
			visited:   []string{"lib in a/Android.bp"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, visited, errs := parseReplacements(t, tc.files)
			if len(errs) > 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if !reflect.DeepEqual(visited, tc.visited) {
				t.Errorf("mutator visited %q, want %q", visited, tc.visited)
			}
			for _, name := range tc.names {
				if got := ctx.moduleGroupFromName(name, nil).modules.firstModule().relBlueprintsFile; got != tc.replacing {
					t.Errorf("the name %s refers to the definition in %s, want %s", name, got, tc.replacing)
				}
			}

			user := ctx.moduleGroupFromName("user", nil)
			if user == nil {
				return
			}
			var deps []Module
			ctx.VisitDirectDeps(user.modules.firstModule().logicModule, func(m Module) { deps = append(deps, m) })
			replacing := ctx.moduleGroupFromName("lib", nil).modules.firstModule().logicModule
			if want := []Module{replacing}; !reflect.DeepEqual(deps, want) {
				t.Errorf("user depends on %v, want the replacing definition %v", deps, want)
			}
		})
	}
}

func TestReplacedReceivesTheEntry(t *testing.T) {
	ctx, _, errs := parseReplacements(t, map[string]string{
		"a/Android.bp":   `replacing_module { name: "lib" }`,
		"a/b/Android.bp": `replacing_module { name: "newlib", replaces: ["a:lib", "c:other"] }`,
	})
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	replacing := ctx.moduleGroupFromName("newlib", nil).modules.firstModule().logicModule.(*replacingModule)
	if want := []ReplacedRef{{Dir: "a", Name: "lib", MakeName: "lib"}}; !reflect.DeepEqual(replacing.replaced, want) {
		t.Errorf("Replaced received %v, want %v", replacing.replaced, want)
	}
}

func TestReplacementRules(t *testing.T) {
	testCases := []struct {
		name  string
		files map[string]string
		errs  []string
	}{
		{
			name: "definition of the name only in another directory",
			files: map[string]string{
				"a/Android.bp": `replacing_module { name: "lib" }`,
				"c/Android.bp": `replacing_module { name: "newlib", replaces: ["b:lib"] }`,
			},
			errs: []string{"c/Android.bp:1:1: module \"newlib\" replaces \"lib\" in b, and another definition of that name " +
				"in the same namespace is left in place. List it in replaces as well.\n" +
				"       a/Android.bp:1:1 <-- definition left in place"},
		},
		{
			name: "duplicate that lists replacements, while a third definition replaces the first",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["x:other"] }`,
				"c/Android.bp":   `replacing_module { name: "newlib", replaces: ["a:lib"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" already defined\n" +
				"       c/Android.bp:1:1 <-- other definition here"},
		},
		{
			name: "replaced definition lists replaces",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib", replaces: ["x:other"] }`,
				"a/b/Android.bp": `replacing_module { name: "newlib", replaces: ["a:lib"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"newlib\" cannot replace \"lib\", which replaces other definitions itself. " +
				"Remove the entry from replaces.\n" +
				"       a/Android.bp:1:1 <-- replaced definition here"},
		},
		{
			name: "definition replaced twice",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"b/Android.bp":   `replacing_module { name: "first", replaces: ["a:lib"] }`,
				"b/c/Android.bp": `replacing_module { name: "second", replaces: ["a:lib"] }`,
			},
			errs: []string{"b/c/Android.bp:1:1: module \"second\" replaces \"lib\", which module \"first\" replaces already. " +
				"Remove one of the two entries.\n" +
				"       b/Android.bp:1:1 <-- other replacing definition here"},
		},
		{
			name: "duplicate that is not replaced",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["x:other"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" already defined\n" +
				"       a/Android.bp:1:1 <-- other definition here"},
		},
		{
			name: "CanReplace fails",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib", irreplaceable: true }`,
				"a/b/Android.bp": `replacing_module { name: "newlib", replaces: ["a:lib"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"newlib\" fails to replace \"lib\""},
		},
		{
			name: "entry that fails to parse",
			files: map[string]string{
				"a/Android.bp": `replacing_module { name: "lib", replaces: ["a"] }`,
			},
			errs: []string{"a/Android.bp:1:1: replaces: \"a\" has no colon"},
		},
		{
			name: "replaced definition creates a module in a load hook and arrives first",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib", create: "extra" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a:lib"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" defined at a/Android.bp:1:1 creates other modules in a load hook, " +
				"so it can neither replace another definition nor be replaced. Remove the entry from replaces."},
		},
		{
			name: "replaced definition creates a module in a load hook and arrives second",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib", replaces: ["a/b:lib"] }`,
				"a/b/Android.bp": `replacing_module { name: "lib", create: "extra" }`,
			},
			errs: []string{"a/Android.bp:1:1: module \"lib\" defined at a/b/Android.bp:1:1 creates other modules in a load hook, " +
				"so it can neither replace another definition nor be replaced. Remove the entry from replaces."},
		},
		{
			name: "replacing definition creates a module in a load hook",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "newlib", replaces: ["a:lib"], create: "extra" }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"newlib\" defined at a/b/Android.bp:1:1 creates other modules in a load hook, " +
				"so it can neither replace another definition nor be replaced. Remove the entry from replaces."},
		},
		{
			name: "module of another name created by a load hook",
			files: map[string]string{
				"Android.bp":   `replacing_module { name: "creator", create: "lib" }`,
				"a/Android.bp": `replacing_module { name: "newlib", replaces: [".:lib"] }`,
			},
			errs: []string{"a/Android.bp:1:1: module \"newlib\" cannot replace \"lib\", which module \"creator\" creates. " +
				"Remove the entry from replaces.\n" +
				"       Android.bp:1:1 <-- creating definition here"},
		},
		{
			name: "module of the same name created by a load hook",
			files: map[string]string{
				"Android.bp":   `replacing_module { name: "creator", create: "lib" }`,
				"a/Android.bp": `replacing_module { name: "lib", replaces: [".:lib"] }`,
			},
			errs: []string{"a/Android.bp:1:1: module \"lib\" already defined\n" +
				"       Android.bp:1:1 <-- previous definition here"},
		},
		{
			name: "module created by a mutator of another module",
			files: map[string]string{
				"Android.bp":   `replacing_module { name: "creator" }`,
				"a/Android.bp": `replacing_module { name: "lib" }`,
			},
			errs: []string{"Android.bp:1:1: module \"lib\" already defined\n" +
				"       a/Android.bp:1:1 <-- previous definition here"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, errs := parseReplacements(t, tc.files)
			var gotErrs []string
			for _, err := range errs {
				gotErrs = append(gotErrs, err.Error())
			}
			if !reflect.DeepEqual(gotErrs, tc.errs) {
				t.Errorf("got errors %q, want %q", gotErrs, tc.errs)
			}
		})
	}
}
