package remoteunlock

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"
)

// Audit source, including the Darwin-only fixture, without formatting
// any offending expression. Standalone cross-compiled binaries lack it.
func TestUnlockFixturePrivacy(t *testing.T) {
	for _, name := range []string{"full_lease_test.go", "manager_test.go", "../input/injector_darwin_test.go"} {
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, name, nil, 0)
		if os.IsNotExist(err) {
			t.Skip("source unavailable")
		}
		if err != nil {
			t.Fatal("cannot inspect unlock fixtures")
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.KeyValueExpr:
				if id, ok := n.Key.(*ast.Ident); ok && (id.Name == "HIDCode" || id.Name == "Text" || id.Name == "Modifiers") {
					switch n.Value.(type) {
					case *ast.BasicLit, *ast.CompositeLit:
						t.Errorf("%s contains a literal input fixture", files.Position(n.Pos()))
					}
				}
			case *ast.CallExpr:
				fn, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || fn.Sel.Name != "Fatalf" {
					break
				}
				for _, arg := range n.Args[1:] {
					if field, ok := arg.(*ast.SelectorExpr); ok && field.Sel.Name == "Event" {
						t.Errorf("%s formats an input event", files.Position(n.Pos()))
					}
					if id, ok := arg.(*ast.Ident); ok && id.Name == "raw" && name == "../input/injector_darwin_test.go" {
						t.Errorf("%s formats a serialized command", files.Position(n.Pos()))
					}
				}
			}
			return true
		})
	}
}
