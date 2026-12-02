package parser

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type JSParser struct{}

func NewJSParser() *JSParser {
	return &JSParser{}
}

var (
	importFromRegex    = regexp.MustCompile(`^import\s+.*?\s+from\s+['"]([^'"]+)['"]`)
	importSideEffect   = regexp.MustCompile(`^import\s*['"]([^'"]+)['"]`)
	requireRegex       = regexp.MustCompile(`\brequire\s*\(\s*['"]([^'"]+)['"]\s*\)`)
	exportFromRegex    = regexp.MustCompile(`^export\s+.*?\s+from\s+['"]([^'"]+)['"]`)
	exportRegex        = regexp.MustCompile(`^export\s+(?:default\s+)?(?:const|let|var|function|class|interface|type|enum)\s+([A-Za-z_$][\w$]*)`)
	exportAllRegex     = regexp.MustCompile(`^export\s+\*\s+from\s+['"]([^'"]+)['"]`)
	functionRegex      = regexp.MustCompile(`^(?:async\s+)?function\s+([A-Za-z_$][\w$]*)`)
	classRegex         = regexp.MustCompile(`^class\s+([A-Za-z_$][\w$]*)`)
	arrowRegex         = regexp.MustCompile(`^(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*(?:async\s*)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*=>`)
	tsDeclarationRegex = regexp.MustCompile(`^(?:interface|type|enum)\s+([A-Za-z_$][\w$]*)`)
)

func (p *JSParser) ParseFile(path string) (*ParseResult, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	return p.ParseSource(path, content)
}

func (p *JSParser) ParseSource(path string, content []byte) (*ParseResult, error) {
	result := &ParseResult{
		File:     path,
		Language: detectJSType(path),
		Imports:  []string{},
		Exports:  []string{},
		Symbols:  []Symbol{},
	}

	seenImports := make(map[string]bool)
	seenSymbols := make(map[string]bool)
	lines := strings.Split(string(content), "\n")
	for index, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "*") {
			continue
		}
		lineNumber := index + 1

		addImport := func(imported string) {
			imported = strings.TrimSpace(imported)
			if imported != "" && !seenImports[imported] {
				seenImports[imported] = true
				result.Imports = append(result.Imports, imported)
			}
		}
		addSymbol := func(name, symbolType string) {
			key := fmt.Sprintf("%s|%s|%d", name, symbolType, lineNumber)
			if name == "" || seenSymbols[key] {
				return
			}
			seenSymbols[key] = true
			result.Symbols = append(result.Symbols, Symbol{
				Name: name,
				Type: symbolType,
				Location: Location{
					File: path,
					Line: lineNumber,
				},
			})
		}
		addExport := func(name string) {
			if name == "" {
				return
			}
			for _, existing := range result.Exports {
				if existing == name {
					return
				}
			}
			result.Exports = append(result.Exports, name)
		}

		if matches := importFromRegex.FindStringSubmatch(line); len(matches) > 1 {
			addImport(matches[1])
		} else if matches := importSideEffect.FindStringSubmatch(line); len(matches) > 1 {
			addImport(matches[1])
		}
		if matches := requireRegex.FindStringSubmatch(line); len(matches) > 1 {
			addImport(matches[1])
		}
		if matches := exportAllRegex.FindStringSubmatch(line); len(matches) > 1 {
			addImport(matches[1])
		} else if matches := exportFromRegex.FindStringSubmatch(line); len(matches) > 1 {
			addImport(matches[1])
		}
		if matches := exportRegex.FindStringSubmatch(line); len(matches) > 1 {
			addExport(matches[1])
			addSymbol(matches[1], "export")
		}
		if matches := functionRegex.FindStringSubmatch(line); len(matches) > 1 {
			addSymbol(matches[1], "function")
		}
		if matches := classRegex.FindStringSubmatch(line); len(matches) > 1 {
			addSymbol(matches[1], "class")
		}
		if matches := arrowRegex.FindStringSubmatch(line); len(matches) > 1 {
			addSymbol(matches[1], "function")
		}
		if matches := tsDeclarationRegex.FindStringSubmatch(line); len(matches) > 1 {
			addSymbol(matches[1], "type")
		}
	}

	result.Dependencies = append([]string(nil), result.Imports...)
	return result, nil
}

func (p *JSParser) SupportedExtensions() []string {
	return []string{".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs"}
}

func detectJSType(path string) string {
	switch filepath.Ext(path) {
	case ".ts", ".tsx":
		return "ts"
	default:
		return "js"
	}
}

func FindPackageJSON(root string) (string, error) {
	path := filepath.Join(root, "package.json")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("no package.json found in %s", root)
}
