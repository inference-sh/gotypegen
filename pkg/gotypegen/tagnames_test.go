package gotypegen

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const (
	tagNameSingle  = `q': __import__('pathlib').Path('PWNED_Q').touch() #`
	tagNameDouble  = `d") or __import__('pathlib').Path('PWNED_D').touch() #`
	tagNameNewline = "a\n}; evil(); const z = {b"
)

// Wire names come from struct tags and are written into the generated
// Python as dict keys and pydantic aliases. A quote in the name must stay
// data: importing the module keeps the exact keys and runs nothing.
func TestPyTagNamesStayData(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	check := `import gen
want = {` + pyRepr(tagNameSingle) + `, ` + pyRepr(tagNameDouble) + `, ` + pyRepr(tagNameNewline) + `}
tags = gen.Names.__dict__["_field_tags"]
assert set(tags) == want, tags
assert tags[` + pyRepr(tagNameDouble) + `] == {"merge": "replace"}, tags
`
	for _, style := range []string{"", "pydantic"} {
		t.Run("style="+style, func(t *testing.T) {
			if style == "pydantic" {
				if exec.Command(py, "-c", "import pydantic").Run() != nil {
					t.Skip("pydantic not installed")
				}
			}
			gen := loadFixtureDir(t, "testdata/tagnames", &PackageConfig{PythonStyle: style, FieldTags: []string{"merge"}})
			out, err := gen.GeneratePython()
			if err != nil {
				t.Fatalf("GeneratePython: %v", err)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gen.py"), []byte(out), 0o644); err != nil {
				t.Fatal(err)
			}
			script := check
			if style == "pydantic" {
				// The pydantic header imports BaseModel only; Field is provided
				// here so the class body evaluates the aliases.
				script = "import builtins, pydantic\nbuiltins.Field = pydantic.Field\n" + script
				script += `aliases = {f.alias for f in gen.Names.model_fields.values()}
assert aliases == want, aliases
`
			} else {
				script += `assert set(gen.Names.__annotations__) == want, gen.Names.__annotations__
`
			}
			cmd := exec.Command(py, "-c", "import sys; sys.path.insert(0, '.')\n"+script)
			cmd.Dir = dir
			b, err := cmd.CombinedOutput()
			for _, marker := range []string{"PWNED_Q", "PWNED_D"} {
				if _, statErr := os.Stat(filepath.Join(dir, marker)); statErr == nil {
					t.Errorf("importing the generated module ran code from a struct tag (%s created)", marker)
				}
			}
			if err != nil {
				t.Fatalf("python: %v\n%s\n%s", err, b, out)
			}
		})
	}
}

// TypeScript property keys and _fieldTags keys from struct tags are quoted
// and escaped when they are not identifiers.
func TestTSTagNamesStayData(t *testing.T) {
	gen := loadFixtureDir(t, "testdata/tagnames", &PackageConfig{FieldTags: []string{"merge"}})
	out, err := gen.Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for _, key := range []string{
		`'q\': __import__(\'pathlib\').Path(\'PWNED_Q\').touch() #'`,
		`'d") or __import__(\'pathlib\').Path(\'PWNED_D\').touch() #'`,
		`'a\u000a}; evil(); const z = {b'`,
	} {
		mustContain(t, out, key+": string;")
		mustContain(t, out, key+": {merge: ")
	}
}

// pyRepr is s as a Python literal for the check scripts, written by
// encoding/json so it does not depend on the generator's quoting.
func pyRepr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
