package parser

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type PythonParser struct{}

func NewPythonParser() *PythonParser {
	return &PythonParser{}
}

type pythonBlock struct {
	kind   string
	indent int
}

func (p *PythonParser) ParseFile(path string) (*ParseResult, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	return p.ParseSource(path, content)
}

func (p *PythonParser) ParseSource(path string, content []byte) (*ParseResult, error) {
	result := &ParseResult{
		File:     path,
		Language: "python",
		Imports:  []string{},
		Exports:  []string{},
		Symbols:  []Symbol{},
	}

	seenImports := make(map[string]bool)
	seenExports := make(map[string]bool)
	blocks := make([]pythonBlock, 0)
	lines := strings.Split(string(content), "\n")
	for index, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "@") {
			continue
		}
		indent := len(rawLine) - len(strings.TrimLeft(rawLine, " \t"))
		for len(blocks) > 0 && indent <= blocks[len(blocks)-1].indent {
			blocks = blocks[:len(blocks)-1]
		}
		moduleLevel := len(blocks) == 0
		inClass := false
		for _, block := range blocks {
			if block.kind == "class" {
				inClass = true
				break
			}
		}
		lineNumber := index + 1

		addImport := func(imported string) {
			imported = strings.TrimSpace(imported)
			if imported != "" && !seenImports[imported] {
				seenImports[imported] = true
				result.Imports = append(result.Imports, imported)
			}
		}
		addExport := func(name string) {
			if name == "" || strings.HasPrefix(name, "_") || seenExports[name] {
				return
			}
			seenExports[name] = true
			result.Exports = append(result.Exports, name)
		}
		addSymbol := func(name, symbolType string) {
			if name == "" {
				return
			}
			result.Symbols = append(result.Symbols, Symbol{
				Name: name,
				Type: symbolType,
				Location: Location{
					File: path,
					Line: lineNumber,
				},
			})
		}

		if strings.HasPrefix(trimmed, "import ") {
			for _, imported := range strings.Split(strings.TrimPrefix(trimmed, "import "), ",") {
				imported = strings.TrimSpace(strings.SplitN(imported, " as ", 2)[0])
				addImport(imported)
			}
		}
		if strings.HasPrefix(trimmed, "from ") {
			parts := strings.SplitN(trimmed, " import ", 2)
			if len(parts) == 2 {
				module := strings.TrimSpace(strings.TrimPrefix(parts[0], "from "))
				addImport(module)
				if module != "" && strings.Trim(module, ".") == "" {
					for _, imported := range strings.Split(parts[1], ",") {
						name := strings.TrimSpace(strings.SplitN(imported, " as ", 2)[0])
						if name != "" && name != "*" {
							addImport(module + name)
						}
					}
				}
			}
		}

		switch {
		case strings.HasPrefix(trimmed, "class "):
			name := strings.TrimPrefix(trimmed, "class ")
			if index := strings.IndexAny(name, "(: "); index >= 0 {
				name = name[:index]
			}
			name = strings.TrimSpace(name)
			addSymbol(name, "class")
			if moduleLevel {
				addExport(name)
			}
			blocks = append(blocks, pythonBlock{kind: "class", indent: indent})
		case strings.HasPrefix(trimmed, "def ") || strings.HasPrefix(trimmed, "async def "):
			isAsync := strings.HasPrefix(trimmed, "async def ")
			name := strings.TrimPrefix(trimmed, "def ")
			if isAsync {
				name = strings.TrimPrefix(trimmed, "async def ")
			}
			if index := strings.Index(name, "("); index >= 0 {
				name = name[:index]
			}
			name = strings.TrimSpace(name)
			symbolType := "function"
			if inClass {
				symbolType = "method"
			}
			if isAsync {
				symbolType = "async_" + symbolType
			}
			addSymbol(name, symbolType)
			if moduleLevel {
				addExport(name)
			}
			blocks = append(blocks, pythonBlock{kind: "function", indent: indent})
		default:
			if moduleLevel && strings.Contains(trimmed, "=") {
				name := strings.TrimSpace(strings.SplitN(trimmed, "=", 2)[0])
				if isPythonConstant(name) {
					addExport(name)
					addSymbol(name, "constant")
				}
			}
		}
	}

	result.Dependencies = append([]string(nil), result.Imports...)
	return result, nil
}

func (p *PythonParser) SupportedExtensions() []string {
	return []string{".py"}
}

func isPythonConstant(name string) bool {
	if name == "" || strings.HasPrefix(name, "_") {
		return false
	}
	for _, r := range name {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func FindPythonProjectRoot(path string) (string, error) {
	for _, name := range []string{"pyproject.toml", "setup.py", "requirements.txt", "Pipfile"} {
		fullPath := filepath.Join(path, name)
		if _, err := os.Stat(fullPath); err == nil {
			return path, nil
		}
	}
	parent := filepath.Dir(path)
	if parent != path {
		return FindPythonProjectRoot(parent)
	}
	return "", fmt.Errorf("no Python project root found")
}
