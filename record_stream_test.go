// SPDX-FileCopyrightText: The halogenOS Project
// SPDX-License-Identifier: Apache-2.0

package blueprint

import (
	"bytes"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/blueprint/dbtools"
	"github.com/google/blueprint/pathtools"
)

const testRecordStreamPath = "out/records.txt"

// recordModule writes each of its records into the test record stream.
type recordModule struct {
	ModuleBase
	SimpleName
	properties struct {
		Records []string
	}
}

func newRecordModule() (Module, []interface{}) {
	m := &recordModule{}
	return m, []interface{}{&m.SimpleName.Properties, &m.properties}
}

// GenerateBuildActions frees the module, as only freed modules are cached.
func (m *recordModule) GenerateBuildActions(ctx ModuleContext) {
	for _, record := range m.properties.Records {
		ctx.WriteRecord(testRecordStreamPath, record)
	}
	ctx.FreeModuleAfterGenerateBuildActions()
}

// newRecordStreamFs returns a mock file system with a Blueprints file, which recordStreamSetup
// replaces, and the module list that refers to it.
func newRecordStreamFs() pathtools.FileSystem {
	return pathtools.MockFs(map[string][]byte{"Android.bp": nil, MockModuleListFile: []byte("Android.bp")})
}

// parseRecordStreamBp parses bp on fs with the module type that writes records.
func parseRecordStreamBp(t *testing.T, fs pathtools.FileSystem, bp string) *Context {
	t.Helper()
	ctx := NewContext()
	writeTestFile(t, fs, "Android.bp", bp)
	ctx.SetFs(fs)
	ctx.SetModuleListFile(MockModuleListFile)
	ctx.RegisterModuleType("record_module", newRecordModule)
	if _, errs := ctx.ParseBlueprintsFiles("Android.bp", nil); len(errs) > 0 {
		t.Fatalf("unexpected parse errors: %v", errs)
	}
	if _, errs := ctx.ResolveDependencies(nil); len(errs) > 0 {
		t.Fatalf("unexpected dependency errors: %v", errs)
	}
	return ctx
}

// recordStreamSetup parses bp on fs and registers the test record stream.
func recordStreamSetup(t *testing.T, fs pathtools.FileSystem, bp string) *Context {
	t.Helper()
	ctx := parseRecordStreamBp(t, fs, bp)
	ctx.RegisterRecordStream(testRecordStreamPath, "header")
	return ctx
}

// analyzeWithRecordStream runs an analysis of bp on fs that writes the test record stream, and
// returns the dependencies of the analysis.
func analyzeWithRecordStream(t *testing.T, fs pathtools.FileSystem, bp string) []string {
	t.Helper()
	ctx := recordStreamSetup(t, fs, bp)
	deps, errs := ctx.PrepareBuildActions(nil)
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	return deps
}

func writeTestFile(t *testing.T, fs pathtools.FileSystem, path, content string) {
	t.Helper()
	file, err := fs.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, OutFilePermissions)
	if err != nil {
		t.Fatalf("could not open %s: %s", path, err)
	}
	defer file.Close()
	if _, err := io.WriteString(file, content); err != nil {
		t.Fatalf("could not write %s: %s", path, err)
	}
}

func readTestFile(t *testing.T, fs pathtools.FileSystem, path string) string {
	t.Helper()
	file, err := fs.Open(path)
	if err != nil {
		t.Fatalf("could not open %s: %s", path, err)
	}
	defer file.Close()
	content, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("could not read %s: %s", path, err)
	}
	return string(content)
}

// sortRecordLines returns the content of a record stream file with the lines after the header in
// sorted order, since modules write them in no particular order.
func sortRecordLines(content string) string {
	header, rest, _ := strings.Cut(content, "\n")
	lines := strings.SplitAfter(rest, "\n")
	slices.Sort(lines)
	return header + "\n" + strings.Join(lines, "")
}

func checkNoTempFile(t *testing.T, fs pathtools.FileSystem) {
	t.Helper()
	if exists, _, _ := fs.Exists(testRecordStreamPath + ".tmp"); exists {
		t.Errorf("the temporary file of the record stream is left behind")
	}
}

const recordStreamBp = `
	record_module {
		name: "a",
		records: ["a"],
	}
	record_module {
		name: "b",
		records: ["b2", "b1"],
	}
`

func TestRecordStreamWritesLinesOfModules(t *testing.T) {
	fs := newRecordStreamFs()
	deps := analyzeWithRecordStream(t, fs, recordStreamBp)

	got := sortRecordLines(readTestFile(t, fs, testRecordStreamPath))
	if want := "header\na\nb1\nb2\n"; got != want {
		t.Errorf("want %q, got %q", want, got)
	}
	if slices.Contains(deps, testRecordStreamPath) {
		t.Errorf("want the file that contains the record stream, which the analysis wrote, outside the dependencies, got %q", deps)
	}
	checkNoTempFile(t, fs)
}

func TestRecordStreamReplacesFileOnlyWhenLinesChange(t *testing.T) {
	// Module b writes b2 before b1, so no analysis writes this order, and a file in this order
	// can only be left by the test itself.
	const reordered = "header\nb1\nb2\na\n"
	testCases := []struct {
		description string
		// change edits the files that the first analysis left before the second one runs.
		change func(t *testing.T, fs pathtools.FileSystem)
		bp     string
		want   string
	}{
		{
			description: "the same lines in another order keep the file",
			bp:          recordStreamBp,
			want:        reordered,
		},
		{
			description: "a changed line replaces the file",
			bp:          strings.Replace(recordStreamBp, `"b1"`, `"b3"`, 1),
			want:        "header\na\nb2\nb3\n",
		},
		{
			description: "a missing file is written again",
			change: func(t *testing.T, fs pathtools.FileSystem) {
				fs.Remove(testRecordStreamPath)
			},
			bp:   recordStreamBp,
			want: "header\na\nb1\nb2\n",
		},
		{
			description: "a file with other lines is replaced",
			change: func(t *testing.T, fs pathtools.FileSystem) {
				writeTestFile(t, fs, testRecordStreamPath, "header\nb1\na\n")
			},
			bp:   recordStreamBp,
			want: "header\na\nb1\nb2\n",
		},
		{
			description: "a file whose last line has no line break is replaced",
			change: func(t *testing.T, fs pathtools.FileSystem) {
				writeTestFile(t, fs, testRecordStreamPath, "header\nb1\nb2\na\nb3")
			},
			bp:   recordStreamBp,
			want: "header\na\nb1\nb2\n",
		},
	}

	for _, test := range testCases {
		t.Run(test.description, func(t *testing.T) {
			fs := newRecordStreamFs()
			analyzeWithRecordStream(t, fs, recordStreamBp)
			writeTestFile(t, fs, testRecordStreamPath, reordered)
			if test.change != nil {
				test.change(t, fs)
			}

			analyzeWithRecordStream(t, fs, test.bp)

			got := readTestFile(t, fs, testRecordStreamPath)
			if got != reordered {
				got = sortRecordLines(got)
			}
			if got != test.want {
				t.Errorf("want %q, got %q", test.want, got)
			}
			checkNoTempFile(t, fs)
		})
	}
}

func TestRecordStreamKeepsFileOfFailedAnalysis(t *testing.T) {
	fs := newRecordStreamFs()
	analyzeWithRecordStream(t, fs, recordStreamBp)
	before := readTestFile(t, fs, testRecordStreamPath)

	ctx := recordStreamSetup(t, fs, strings.Replace(recordStreamBp, `"b1"`, `"b\n1"`, 1))
	_, errs := ctx.PrepareBuildActions(nil)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "contains a line break") {
		t.Errorf("want the error of the record with a line break, got %v", errs)
	}

	if got := readTestFile(t, fs, testRecordStreamPath); got != before {
		t.Errorf("want the file of the first analysis %q, got %q", before, got)
	}
	checkNoTempFile(t, fs)
}

func TestRecordStreamRejectsUnregisteredStream(t *testing.T) {
	ctx := parseRecordStreamBp(t, newRecordStreamFs(), recordStreamBp)
	_, errs := ctx.PrepareBuildActions(nil)
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "is not registered") {
		t.Errorf("want the error of the unregistered record stream, got %v", errs)
	}
}

func TestRecordStreamRestoresLinesOfCachedModules(t *testing.T) {
	testCases := []struct {
		description string
		loseRecords bool
		// wantGenerated is true when the second analysis generates the modules again.
		wantGenerated bool
	}{
		{
			description:   "restored modules write their cached lines",
			wantGenerated: false,
		},
		{
			description:   "modules whose cached lines are lost are generated again",
			loseRecords:   true,
			wantGenerated: true,
		},
	}

	for _, test := range testCases {
		t.Run(test.description, func(t *testing.T) {
			fs := newRecordStreamFs()
			cache := &KeyValueStoreCache{}
			if err := cache.openForTests(); err != nil {
				t.Fatalf("could not open the cache: %s", err)
			}

			ctx := recordStreamSetup(t, fs, recordStreamBp)
			ctx.keyValueStoreCache = cache
			ctx.SetIncrementalEnabled(true)
			if _, errs := ctx.PrepareBuildActions(nil); len(errs) > 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}
			if err := ctx.writeAllModuleActions(newNinjaWriter(bytes.NewBuffer(nil)), true, "test.ninja"); err != nil {
				t.Fatalf("could not write the module actions: %s", err)
			}
			cache.flush()

			// Without the file, the second analysis has to write every line into it again.
			fs.Remove(testRecordStreamPath)
			if test.loseRecords {
				cache.recordsDb = &dbtools.InMemKeyValueStore{}
			}

			ctx = recordStreamSetup(t, fs, recordStreamBp)
			ctx.keyValueStoreCache = cache
			ctx.SetIncrementalEnabled(true)
			ctx.SetIncrementalAnalysis(true)
			if _, errs := ctx.PrepareBuildActions(nil); len(errs) > 0 {
				t.Fatalf("unexpected errors: %v", errs)
			}

			for _, name := range []string{"a", "b"} {
				generated := !ctx.moduleGroupFromName(name, nil).modules.firstModule().incrementalRestored
				if generated != test.wantGenerated {
					t.Errorf("module %s: want generated %t, got %t", name, test.wantGenerated, generated)
				}
			}
			got := sortRecordLines(readTestFile(t, fs, testRecordStreamPath))
			if want := "header\na\nb1\nb2\n"; got != want {
				t.Errorf("want %q, got %q", want, got)
			}
		})
	}
}
