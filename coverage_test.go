package libpq_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Compare the installed headers to actual calls, independently of gen.
// A new extern, an omitted wrapper or a call to a different symbol fails.
func TestPublicAPI(t *testing.T) {
	dir, err := exec.Command("pkg-config", "--variable=includedir", "libpq").Output()
	if err != nil {
		t.Fatal(err)
	}
	// Older libpq.pc files specify -I directly without an includedir.
	if strings.TrimSpace(string(dir)) == "" {
		flags, err := exec.Command("pkg-config", "--cflags-only-I", "libpq").Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, flag := range strings.Fields(string(flags)) {
			path := strings.TrimPrefix(flag, "-I")
			if _, err := os.Stat(filepath.Join(path, "libpq-fe.h")); err == nil {
				dir = []byte(path)
				break
			}
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "api.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	calls := make(map[string]string)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if ok && ast.IsExported(fn.Name.Name) && sel.Sel.Name == lowerPrefix(fn.Name.Name) {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "C" {
					calls[sel.Sel.Name] = fn.Name.Name
				}
			}
			return true
		})
	}
	strip := regexp.MustCompile(`(?s)/\*.*?\*/`)
	extern := regexp.MustCompile(`(?m)^extern\s+[^";(]+?\b(\w+)\s*\(`)
	count := 0
	for _, header := range []string{"libpq-fe.h", "libpq-events.h"} {
		data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), header))
		if err != nil {
			t.Fatal(err)
		}
		data = strip.ReplaceAll(data, nil)
		matches := extern.FindAllSubmatch(data, -1)
		if len(matches) < 5 {
			t.Fatalf("failed to read declarations from %s", header)
		}
		for _, match := range matches {
			name := string(match[1])
			if calls[name] == "" {
				t.Errorf("%s: missing binding to %s", header, name)
			}
			count++
		}
	}
	t.Logf("verified %d native function bindings", count)
}

func lowerPrefix(name string) string {
	if strings.HasPrefix(name, "Lo_") || strings.HasPrefix(name, "Pg_") {
		return strings.ToLower(name[:1]) + name[1:]
	}
	return name
}
