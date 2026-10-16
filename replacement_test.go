// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"reflect"
	"sync"
	"testing"
)

type replacingProperties struct {
	Name     string
	Replaces []string
	// The name of a module created by a load hook, when set.
	Create string
}

type replacingModule struct {
	baseTestModule
	properties replacingProperties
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

func (m *replacingModule) ReplacedDirs() []string {
	return m.properties.Replaces
}

// createReplacingMutator lets the module named "creator" create a module named "lib" that lists
// the directory "a" as replaced.
func createReplacingMutator(ctx BottomUpMutatorContext) {
	if ctx.ModuleName() != "creator" {
		return
	}
	ctx.CreateModule(newReplacingModule, "replacing_module", &replacingProperties{Name: "lib", Replaces: []string{"a"}})
}

// parseReplacements parses the given Blueprints files and resolves dependencies. It returns the
// context, the errors, and a list with one Blueprints file for each module named "lib" that a
// mutator visited.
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
		if mctx.ModuleName() == "lib" {
			lock.Lock()
			defer lock.Unlock()
			visited = append(visited, mctx.BlueprintsFile())
		}
	})

	_, errs := ctx.ParseFileList(".", fileList, nil)
	if len(errs) == 0 {
		_, errs = ctx.ResolveDependencies(nil)
	}
	return ctx, visited, errs
}

func TestReplacementInBothArrivalOrders(t *testing.T) {
	testCases := []struct {
		name  string
		files map[string]string
	}{
		{
			name: "replaced definition arrives first",
			files: map[string]string{
				"Android.bp":     `replacing_module { name: "user", deps: ["lib"] }`,
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a"] }`,
			},
		},
		{
			name: "replacing definition arrives first",
			files: map[string]string{
				"Android.bp":     `replacing_module { name: "user", deps: ["lib"] }`,
				"a/Android.bp":   `replacing_module { name: "lib", replaces: ["a/b"] }`,
				"a/b/Android.bp": `replacing_module { name: "lib" }`,
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, visited, errs := parseReplacements(t, tc.files)
			if len(errs) > 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			replacing := ctx.moduleGroupFromName("lib", nil).modules.firstModule()
			if len(replacing.logicModule.(*replacingModule).ReplacedDirs()) == 0 {
				t.Errorf("the name lib belongs to the definition in %s, which replaces nothing", replacing.relBlueprintsFile)
			}
			if want := []string{replacing.relBlueprintsFile}; !reflect.DeepEqual(visited, want) {
				t.Errorf("mutator visited lib in %v, want %v", visited, want)
			}

			user := ctx.moduleGroupFromName("user", nil).modules.firstModule().logicModule
			var deps []Module
			ctx.VisitDirectDeps(user, func(m Module) { deps = append(deps, m) })
			if want := []Module{replacing.logicModule}; !reflect.DeepEqual(deps, want) {
				t.Errorf("user depends on %v, want the replacing definition %v", deps, want)
			}
		})
	}
}

func TestReplacementRules(t *testing.T) {
	testCases := []struct {
		name  string
		files map[string]string
		// The Blueprints file in which the definition visited by the mutator sits, when the files
		// are expected to parse.
		visited string
		errs    []string
	}{
		{
			name: "listed directory defines no module of the name",
			files: map[string]string{
				"a/Android.bp": `replacing_module { name: "lib", replaces: ["c"] }`,
			},
			visited: "a/Android.bp",
		},
		{
			name: "third definition",
			files: map[string]string{
				"a/Android.bp":     `replacing_module { name: "lib" }`,
				"a/b/Android.bp":   `replacing_module { name: "lib", replaces: ["a"] }`,
				"a/b/c/Android.bp": `replacing_module { name: "lib", replaces: ["a"] }`,
			},
			errs: []string{"a/b/c/Android.bp:1:1: module \"lib\" already defined\n" +
				"       a/b/Android.bp:1:1 <-- previous definition here"},
		},
		{
			name: "replacing definition lists two definitions",
			files: map[string]string{
				"a/Android.bp":     `replacing_module { name: "lib" }`,
				"a/b/Android.bp":   `replacing_module { name: "lib", replaces: ["a", "a/b/c"] }`,
				"a/b/c/Android.bp": `replacing_module { name: "lib" }`,
			},
			errs: []string{"a/b/c/Android.bp:1:1: module \"lib\" already defined\n" +
				"       a/b/Android.bp:1:1 <-- previous definition here"},
		},
		{
			name: "definitions list each other",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib", replaces: ["a/b"] }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" already defined\n" +
				"       a/Android.bp:1:1 <-- previous definition here"},
		},
		{
			name: "other type",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `other_replacing_module { name: "lib", replaces: ["a"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" of type other_replacing_module replaces a module of type replacing_module\n" +
				"       a/Android.bp:1:1 <-- replaced definition here"},
		},
		{
			name: "other type, replacing definition arrives first",
			files: map[string]string{
				"a/Android.bp":   `other_replacing_module { name: "lib", replaces: ["a/b"] }`,
				"a/b/Android.bp": `replacing_module { name: "lib" }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" of type other_replacing_module replaces a module of type replacing_module\n" +
				"       a/Android.bp:1:1 <-- replacing definition here"},
		},
		{
			name: "replaced definition creates a module in a load hook and arrives first",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib", create: "extra" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" defined at a/Android.bp:1:1 creates other modules in a load hook, " +
				"so it can neither replace another definition nor be replaced. Rename one of the two definitions, or remove one of them.\n" +
				"       a/Android.bp:1:1 <-- replaced definition here"},
		},
		{
			name: "replaced definition creates a module in a load hook and arrives second",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib", replaces: ["a/b"] }`,
				"a/b/Android.bp": `replacing_module { name: "lib", create: "extra" }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" defined at a/b/Android.bp:1:1 creates other modules in a load hook, " +
				"so it can neither replace another definition nor be replaced. Rename one of the two definitions, or remove one of them.\n" +
				"       a/Android.bp:1:1 <-- replacing definition here"},
		},
		{
			name: "replacing definition creates a module in a load hook",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a"], create: "extra" }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" defined at a/b/Android.bp:1:1 creates other modules in a load hook, " +
				"so it can neither replace another definition nor be replaced. Rename one of the two definitions, or remove one of them.\n" +
				"       a/Android.bp:1:1 <-- replaced definition here"},
		},
		{
			name: "trailing slash",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a/"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" already defined\n" +
				"       a/Android.bp:1:1 <-- previous definition here"},
		},
		{
			name: "file name",
			files: map[string]string{
				"a/Android.bp":   `replacing_module { name: "lib" }`,
				"a/b/Android.bp": `replacing_module { name: "lib", replaces: ["a/Android.bp"] }`,
			},
			errs: []string{"a/b/Android.bp:1:1: module \"lib\" already defined\n" +
				"       a/Android.bp:1:1 <-- previous definition here"},
		},
		{
			name: "module created by a load hook of another module",
			files: map[string]string{
				"Android.bp":   `replacing_module { name: "creator", create: "lib" }`,
				"a/Android.bp": `replacing_module { name: "lib", replaces: ["."] }`,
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
			_, visited, errs := parseReplacements(t, tc.files)
			var gotErrs []string
			for _, err := range errs {
				gotErrs = append(gotErrs, err.Error())
			}
			if !reflect.DeepEqual(gotErrs, tc.errs) {
				t.Errorf("got errors %q, want %q", gotErrs, tc.errs)
			}
			if tc.visited != "" && !reflect.DeepEqual(visited, []string{tc.visited}) {
				t.Errorf("mutator visited lib in %v, want [%s]", visited, tc.visited)
			}
		})
	}
}
