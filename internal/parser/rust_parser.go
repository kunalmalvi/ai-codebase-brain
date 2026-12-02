package parser

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type RustParser struct{}

func NewRustParser() *RustParser {
	return &RustParser{}
}

var (
	rustUseRegex    = regexp.MustCompile(`^use\s+([^;]+);`)
	rustModRegex    = regexp.MustCompile(`^(pub(?:\([^)]*\))?\s+)?mod\s+([a-zA-Z0-9_]+)`)
	rustStructRegex = regexp.MustCompile(`^(pub(?:\([^)]*\))?\s+)?struct\s+(\w+)`)
	rustEnumRegex   = regexp.MustCompile(`^(pub(?:\([^)]*\))?\s+)?enum\s+(\w+)`)
	rustTraitRegex  = regexp.MustCompile(`^(pub(?:\([^)]*\))?\s+)?trait\s+(\w+)`)
	rustFnRegex     = regexp.MustCompile(`^(pub(?:\([^)]*\))?\s+)?(?:async\s+)?fn\s+(\w+)`)
	rustConstRegex  = regexp.MustCompile(`^(pub(?:\([^)]*\))?\s+)?(?:const|static)\s+(\w+)`)
)

func (p *RustParser) ParseFile(path string) (*ParseResult, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", path, err)
	}
	return p.ParseSource(path, content)
}

func (p *RustParser) ParseSource(path string, content []byte) (*ParseResult, error) {
	result := &ParseResult{
		File:     path,
		Language: "rust",
		Imports:  []string{},
		Exports:  []string{},
		Symbols:  []Symbol{},
	}
	seenExports := make(map[string]bool)
	addExport := func(name string) {
		if name != "" && !seenExports[name] {
			seenExports[name] = true
			result.Exports = append(result.Exports, name)
		}
	}
	addSymbol := func(name, symbolType string, line int) {
		if name == "" {
			return
		}
		result.Symbols = append(result.Symbols, Symbol{
			Name: name,
			Type: symbolType,
			Location: Location{
				File: path,
				Line: line,
			},
		})
	}

	lines := strings.Split(string(content), "\n")
	for index, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#[") {
			continue
		}
		lineNumber := index + 1

		if matches := rustUseRegex.FindStringSubmatch(trimmed); len(matches) > 1 {
			result.Imports = append(result.Imports, strings.TrimSpace(matches[1]))
		}
		if matches := rustModRegex.FindStringSubmatch(trimmed); len(matches) > 2 {
			result.Imports = append(result.Imports, "mod:"+matches[2])
			if matches[1] != "" {
				addExport(matches[2])
			}
		}
		if matches := rustStructRegex.FindStringSubmatch(trimmed); len(matches) > 2 {
			addSymbol(matches[2], "struct", lineNumber)
			if matches[1] != "" {
				addExport(matches[2])
			}
		}
		if matches := rustEnumRegex.FindStringSubmatch(trimmed); len(matches) > 2 {
			addSymbol(matches[2], "enum", lineNumber)
			if matches[1] != "" {
				addExport(matches[2])
			}
		}
		if matches := rustTraitRegex.FindStringSubmatch(trimmed); len(matches) > 2 {
			addSymbol(matches[2], "trait", lineNumber)
			if matches[1] != "" {
				addExport(matches[2])
			}
		}
		if matches := rustFnRegex.FindStringSubmatch(trimmed); len(matches) > 2 {
			addSymbol(matches[2], "function", lineNumber)
			if matches[1] != "" {
				addExport(matches[2])
			}
		}
		if matches := rustConstRegex.FindStringSubmatch(trimmed); len(matches) > 2 {
			addSymbol(matches[2], "constant", lineNumber)
			if matches[1] != "" {
				addExport(matches[2])
			}
		}
	}

	result.Dependencies = append([]string(nil), result.Imports...)
	return result, nil
}

func (p *RustParser) SupportedExtensions() []string {
	return []string{".rs"}
}

func FindRustProjectRoot(path string) (string, error) {
	cargoPath := filepath.Join(path, "Cargo.toml")
	if _, err := os.Stat(cargoPath); err == nil {
		return path, nil
	}
	parent := filepath.Dir(path)
	if parent != path {
		return FindRustProjectRoot(parent)
	}
	return "", fmt.Errorf("no Rust project root found (no Cargo.toml)")
}

func ParseRustWithAST(path string) (*ParseResult, error) {
	return nil, fmt.Errorf("AST parsing not implemented, using regex")
}
