package parser

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// JSParser extracts structure from JavaScript and TypeScript with line-based
// patterns. It handles ES modules, CommonJS, multi-line imports, exported and
// local declarations, and class methods; it is not a full parser.
type JSParser struct{}

func NewJSParser() *JSParser {
	return &JSParser{}
}

var (
	importFromRegex  = regexp.MustCompile(`^import\s+.*?\s+from\s+['"]([^'"]+)['"]`)
	importSideEffect = regexp.MustCompile(`^import\s*['"]([^'"]+)['"]`)
	// Closing line of a multi-line import or re-export: } from "./x";
	closingFromRegex = regexp.MustCompile(`^\}\s*from\s+['"]([^'"]+)['"]`)
	requireRegex     = regexp.MustCompile(`\brequire\s*\(\s*['"]([^'"]+)['"]\s*\)`)
	dynamicImport    = regexp.MustCompile(`\bimport\s*\(\s*['"]([^'"]+)['"]\s*\)`)
	exportFromRegex  = regexp.MustCompile(`^export\s+.*?\s+from\s+['"]([^'"]+)['"]`)
	declarationRegex = regexp.MustCompile(`^(export\s+(?:default\s+)?)?(?:declare\s+)?(?:abstract\s+)?(async\s+function\*?|function\*?|class|interface|type|enum|const|let|var)\s+([A-Za-z_$][\w$]*)`)
	defaultExport    = regexp.MustCompile(`^export\s+default\s+([A-Za-z_$][\w$]*)\s*;?$`)
	namedExports     = regexp.MustCompile(`^export\s*\{([^}]*)\}`)
	commonJSExport   = regexp.MustCompile(`^(?:module\.)?exports\.([A-Za-z_$][\w$]*)\s*=`)
	methodRegex      = regexp.MustCompile(`^(?:(?:public|private|protected|static|async|readonly|override|get|set|abstract)\s+)*\*?([A-Za-z_$#][\w$]*)\s*(?:<[^>]*>)?\s*\(`)
	classArrowRegex  = regexp.MustCompile(`^(?:(?:public|private|protected|static|readonly)\s+)*([A-Za-z_$#][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s*)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*(?::\s*[^=]+)?=>`)
	arrowValueRegex  = regexp.MustCompile(`=\s*(?:async\s*)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*(?::\s*[^=]+)?=>`)
	functionValue    = regexp.MustCompile(`=\s*(?:async\s+)?function\b`)
)

var notMethodNames = map[string]bool{
	"if": true, "for": true, "while": true, "switch": true, "catch": true, "function": true,
	"return": true, "constructor": false, "else": true, "do": true, "try": true, "with": true,
}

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
	seenExports := make(map[string]bool)
	addImport := func(imported string) {
		imported = strings.TrimSpace(imported)
		if imported != "" && !seenImports[imported] {
			seenImports[imported] = true
			result.Imports = append(result.Imports, imported)
		}
	}
	addExport := func(name string) {
		name = strings.TrimSpace(name)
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
			Name:     name,
			Type:     symbolType,
			Location: Location{File: path, Line: line},
		})
	}

	depth := 0
	// classDepths holds the brace depth at which each open class body starts.
	classDepths := []int{}
	inBlockComment := false
	for index, rawLine := range strings.Split(string(content), "\n") {
		lineNumber := index + 1
		line := strings.TrimSpace(rawLine)
		if inBlockComment {
			if end := strings.Index(line, "*/"); end >= 0 {
				inBlockComment = false
				line = strings.TrimSpace(line[end+2:])
			} else {
				continue
			}
		}
		if strings.HasPrefix(line, "/*") && !strings.Contains(line, "*/") {
			inBlockComment = true
			continue
		}
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "*") {
			continue
		}

		for _, re := range []*regexp.Regexp{importFromRegex, importSideEffect, closingFromRegex, exportFromRegex} {
			if matches := re.FindStringSubmatch(line); len(matches) > 1 {
				addImport(matches[1])
				break
			}
		}
		for _, re := range []*regexp.Regexp{requireRegex, dynamicImport} {
			for _, matches := range re.FindAllStringSubmatch(line, -1) {
				addImport(matches[1])
			}
		}

		inClassBody := len(classDepths) > 0 && depth == classDepths[len(classDepths)-1]+1
		switch {
		case declarationRegex.MatchString(line):
			matches := declarationRegex.FindStringSubmatch(line)
			exported, keyword, name := matches[1] != "", strings.TrimSpace(matches[2]), matches[3]
			symbolType := "variable"
			switch {
			case strings.Contains(keyword, "function"):
				symbolType = "function"
			case keyword == "class":
				symbolType = "class"
			case keyword == "interface":
				symbolType = "interface"
			case keyword == "type" || keyword == "enum":
				symbolType = "type"
			case arrowValueRegex.MatchString(line) || functionValue.MatchString(line):
				symbolType = "function"
			case keyword == "const" && depth > 0:
				// Local constants inside functions are noise for navigation.
				symbolType = ""
			}
			if symbolType != "" && (depth == 0 || exported || symbolType != "variable") {
				addSymbol(name, symbolType, lineNumber)
			}
			if exported {
				addExport(name)
			}
			if keyword == "class" {
				classDepths = append(classDepths, depth)
			}
		case inClassBody && classArrowRegex.MatchString(line):
			addSymbol(classArrowRegex.FindStringSubmatch(line)[1], "method", lineNumber)
		case inClassBody && methodRegex.MatchString(line):
			name := methodRegex.FindStringSubmatch(line)[1]
			// A trailing semicolon means a field or call, except for
			// abstract and overload signatures.
			declaration := !strings.HasSuffix(line, ";") || strings.HasPrefix(line, "abstract ")
			if !notMethodNames[name] && declaration {
				addSymbol(name, "method", lineNumber)
			}
		}

		if matches := defaultExport.FindStringSubmatch(line); len(matches) > 1 {
			addExport(matches[1])
		}
		if matches := namedExports.FindStringSubmatch(line); len(matches) > 1 {
			for _, part := range strings.Split(matches[1], ",") {
				fields := strings.Fields(part)
				if len(fields) == 0 {
					continue
				}
				addExport(fields[len(fields)-1])
			}
		}
		if matches := commonJSExport.FindStringSubmatch(line); len(matches) > 1 {
			addExport(matches[1])
			addSymbol(matches[1], "export", lineNumber)
		}

		opens, closes := countBraces(line)
		depth += opens - closes
		if depth < 0 {
			depth = 0
		}
		for len(classDepths) > 0 && depth <= classDepths[len(classDepths)-1] && closes > 0 {
			classDepths = classDepths[:len(classDepths)-1]
		}
	}

	result.Dependencies = append([]string(nil), result.Imports...)
	return result, nil
}

// countBraces counts braces outside string literals and line comments.
func countBraces(line string) (int, int) {
	opens, closes := 0, 0
	var quote byte
	for index := 0; index < len(line); index++ {
		char := line[index]
		if quote != 0 {
			if char == '\\' {
				index++
				continue
			}
			if char == quote {
				quote = 0
			}
			continue
		}
		switch char {
		case '"', '\'', '`':
			quote = char
		case '/':
			if index+1 < len(line) && line[index+1] == '/' {
				return opens, closes
			}
		case '{':
			opens++
		case '}':
			closes++
		}
	}
	return opens, closes
}

func (p *JSParser) SupportedExtensions() []string {
	return []string{".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".mts", ".cts"}
}

func detectJSType(path string) string {
	switch filepath.Ext(path) {
	case ".ts", ".tsx", ".mts", ".cts":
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
