package secrets

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// 2.5.1 SG2.10: every production seal is bound to its row. Once BindSeals has
// run, an unbound value written by a forgotten caller would not open, so this
// holds production code (not tests) to the bound calls: EncryptSetting and
// DecryptSetting (or OpenSetting) for a settings token, Sealer.Seal and
// Sealer.Open with a Binding for a row. The unbound forms are for BindSeals,
// which reads the old values, and for tests.
func TestProductionSealsAreBound(t *testing.T) {
	root := filepath.Join("..", "..")
	forbidden := regexp.MustCompile(`secrets\.EncryptString\(|secrets\.DecryptString\(|\.SealLegacy\(`)
	// Inside this package: the unbound primitives are BindSeals' and the
	// token functions' own.
	inPackage := regexp.MustCompile(`\bDecryptString\(|\bEncryptString\(`)
	allowedInPackage := map[string]bool{
		"blob.go":      true, // defines the token functions
		"kek.go":       true, // defines the primitives
		"seal.go":      true, // SealLegacy, for tests
		"bindseals.go": true, // reads the values sealed before 2.5.1
	}
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", "web", "testdata", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		inSecrets := filepath.Base(filepath.Dir(path)) == "secrets" && strings.Contains(path, filepath.Join("internal", "secrets"))
		for i, line := range strings.Split(string(src), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if forbidden.MatchString(line) {
				bad = append(bad, path+":"+itoa(i+1)+": "+trimmed)
			}
			if inSecrets && !allowedInPackage[filepath.Base(path)] && inPackage.MatchString(line) {
				bad = append(bad, path+":"+itoa(i+1)+": "+trimmed)
			}
		}
		if inSecrets && !allowedInPackage[filepath.Base(path)] {
			lines, err := unboundEnvelopes(path, src)
			if err != nil {
				return err
			}
			for _, l := range lines {
				bad = append(bad, path+":"+itoa(l)+": an envelope call with nil additional data")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		t.Errorf("an unbound seal or open in production code (use EncryptSetting/DecryptSetting or Sealer.Seal/Open with a Binding): %s", b)
	}
}

// unboundEnvelopes is the lines of src where envelopeEncryptAD or
// envelopeDecryptAD is called with a literal nil for its additional data, the
// unbound form (2.7.3: it had functions of its own until then).
func unboundEnvelopes(path string, src []byte) ([]int, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	var out []int
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		fn, _ := c.Fun.(*ast.Ident)
		last, _ := c.Args[len(c.Args)-1].(*ast.Ident)
		if fn != nil && last != nil && last.Name == "nil" && (fn.Name == "envelopeEncryptAD" || fn.Name == "envelopeDecryptAD") {
			out = append(out, fset.Position(c.Pos()).Line)
		}
		return true
	})
	return out, nil
}

func TestAnUnboundEnvelopeIsFoundHoweverItIsWritten(t *testing.T) {
	got, err := unboundEnvelopes("x.go", []byte(`package x
var a = envelopeEncryptAD(kek, []byte(f(v)), nil)
var b = envelopeDecryptAD(kek, ct, n,
	w, nil,
)
var c = envelopeEncryptAD(kek, v, []byte(b))
`))
	if err != nil || !slices.Equal(got, []int{2, 3}) {
		t.Errorf("found lines %v (%v), want 2 and 3", got, err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
