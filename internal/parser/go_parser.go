package parser

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

type GoParser struct{}

func NewGoParser() *GoParser {
	return &GoParser{}
}

func (p *GoParser) ParseFile(path string) (*ParseResult, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	return p.ParseSource(path, src)
}

// ParseSource uses the standard library parser. Files with syntax errors
// still produce the partial AST that go/parser recovers, so a file that is
// mid-edit stays searchable.
func (p *GoParser) ParseSource(path string, src []byte) (*ParseResult, error) {
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if node == nil {
		return nil, fmt.Errorf("failed to parse %s: %w", path, err)
	}

	result := &ParseResult{
		File:     path,
		Language: "go",
		Imports:  []string{},
		Exports:  []string{},
		Symbols:  []Symbol{},
	}
	if err != nil {
		result.ParseError = err.Error()
	}

	location := func(start, end token.Pos) Location {
		return Location{
			File:    path,
			Line:    fset.Position(start).Line,
			EndLine: fset.Position(end).Line,
		}
	}

	for _, imp := range node.Imports {
		if imp.Path != nil {
			result.Imports = append(result.Imports, strings.Trim(imp.Path.Value, "\"`"))
		}
	}

	for _, decl := range node.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name == nil {
				continue
			}
			symbolType := "function"
			if d.Recv != nil {
				symbolType = "method"
			}
			result.Symbols = append(result.Symbols, Symbol{
				Name:     d.Name.Name,
				Type:     symbolType,
				Location: location(d.Pos(), d.End()),
			})
			if d.Recv == nil && d.Name.IsExported() {
				result.Exports = append(result.Exports, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name == nil {
						continue
					}
					symbolType := "type"
					switch s.Type.(type) {
					case *ast.StructType:
						symbolType = "struct"
					case *ast.InterfaceType:
						symbolType = "interface"
					}
					result.Symbols = append(result.Symbols, Symbol{
						Name:     s.Name.Name,
						Type:     symbolType,
						Location: location(s.Pos(), s.End()),
					})
					if s.Name.IsExported() {
						result.Exports = append(result.Exports, s.Name.Name)
					}
				case *ast.ValueSpec:
					symbolType := "variable"
					if d.Tok == token.CONST {
						symbolType = "constant"
					}
					for _, name := range s.Names {
						if !name.IsExported() {
							continue
						}
						result.Exports = append(result.Exports, name.Name)
						result.Symbols = append(result.Symbols, Symbol{
							Name:     name.Name,
							Type:     symbolType,
							Location: location(name.Pos(), s.End()),
						})
					}
				}
			}
		}
	}

	result.Dependencies = append([]string(nil), result.Imports...)
	return result, nil
}

func (p *GoParser) SupportedExtensions() []string {
	return []string{".go"}
}

func FindGoModules(root string) ([]string, error) {
	var modules []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() && info.Name() == "vendor" {
			return filepath.SkipDir
		}
		if info.Name() == "go.mod" {
			modules = append(modules, filepath.Dir(path))
		}
		return nil
	})
	return modules, err
}
