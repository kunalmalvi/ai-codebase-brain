// Package parser extracts imports, exports, and symbols from source files.
package parser

import "path/filepath"

// Parser extracts structure from one source file.
type Parser interface {
	// ParseFile reads and parses the file at path.
	ParseFile(path string) (*ParseResult, error)
	// ParseSource parses already-read content. path is used for language
	// detection and symbol locations only.
	ParseSource(path string, src []byte) (*ParseResult, error)
	SupportedExtensions() []string
}

type ParseResult struct {
	File         string
	Language     string
	Imports      []string
	Exports      []string
	Symbols      []Symbol
	Dependencies []string
	// ParseError is set when the parser recovered from a syntax error and
	// the result is partial.
	ParseError string
}

type Symbol struct {
	Name     string
	Type     string
	Location Location
}

type Location struct {
	File      string
	Line      int
	Column    int
	EndLine   int
	EndColumn int
}

// DetectLanguage maps a file extension to the parser key used by the indexer.
func DetectLanguage(filePath string) string {
	languageMap := map[string]string{
		".go":  "go",
		".js":  "js",
		".jsx": "js",
		".ts":  "ts",
		".tsx": "ts",
		".mjs": "js",
		".cjs": "js",
		".py":  "py",
		".rs":  "rs",
	}
	return languageMap[filepath.Ext(filePath)]
}
